package dispatch

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/acp"
	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/claude"
	"github.com/LeeYudok/dok3orchestrator/internal/codex"
	"github.com/LeeYudok/dok3orchestrator/internal/pi"
	"github.com/LeeYudok/dok3orchestrator/internal/turnwatch"
)

// jobTurn 은 실행기와 무관한 턴 결과다. 실행기별 부가 정보를 함께 담는다.
type jobTurn struct {
	acp.TurnResult
	AllMessages []string
	CostUSD     float64
	Model       string
	Usage       *board.UsageMetrics
}

// jobBackend 는 작업 루프(runJob)가 쓰는 실행기 하나다(#68)
type jobBackend interface {
	// turn 은 프롬프트 하나를 실행한다. t.sid 가 있으면 그 세션을 잇고, 세션 ID 가 정해지면 onSession 을 부른다.
	turn(ctx context.Context, t *agyTurn, prompt string, onSession func(string)) (jobTurn, error)
	// reconnect 는 strict 재개 전에 세션 sid 에 다시 붙는다. 세션을 ID 로만 잇는 실행기는 nil 이다.
	reconnect(ctx context.Context, cwd, sid string) error
	protocol() string
}

type acpBackend struct{ pool *acp.SessionPool }

func (b acpBackend) turn(ctx context.Context, t *agyTurn, prompt string, onSession func(string)) (jobTurn, error) {
	res, err := b.pool.PromptNotify(ctx, t.cwd, prompt, t.sid, t.mode, t.model, onSession)
	return jobTurn{TurnResult: res, Usage: unknownUsage(agyProtocol)}, err
}

func (b acpBackend) reconnect(ctx context.Context, cwd, sid string) error {
	return b.pool.ReconnectContext(ctx, cwd, sid)
}
func (acpBackend) protocol() string { return agyProtocol }

type codexBackend struct {
	target, sandbox string
	command         []string
}

func (b codexBackend) turn(ctx context.Context, t *agyTurn, prompt string, onSession func(string)) (jobTurn, error) {
	res, err := codex.RunAgentEnv(ctx, t.cwd, codex.EffectiveSandbox(b.sandbox, t.sid), prompt, t.sid, b.target, b.command, t.env)
	if err != nil {
		return jobTurn{}, err
	}
	return finishTurn(t, res.ThreadID, res.Response, "end_turn", onSession, jobTurn{
		AllMessages: res.AllMessages,
		Usage:       codexUsageToBoard(res.Usage),
	}), nil
}

func (codexBackend) reconnect(context.Context, string, string) error { return nil }
func (codexBackend) protocol() string                                { return codexProtocol }

type claudeBackend struct{ mode string }

func (b claudeBackend) turn(ctx context.Context, t *agyTurn, prompt string, onSession func(string)) (jobTurn, error) {
	res, err := claude.RunEnv(ctx, t.cwd, b.mode, prompt, t.sid, !t.newSession, t.env)
	if err != nil {
		return jobTurn{}, err
	}
	return finishTurn(t, res.SessionID, res.Response, res.StopReason, onSession, jobTurn{
		CostUSD: res.CostUSD,
		Usage:   unknownUsage(claudeProtocol),
	}), nil
}

func (claudeBackend) reconnect(context.Context, string, string) error { return nil }
func (claudeBackend) protocol() string                                { return claudeProtocol }

type piBackend struct {
	command        []string
	sandbox, model string
}

func (b piBackend) turn(ctx context.Context, t *agyTurn, prompt string, onSession func(string)) (jobTurn, error) {
	res, err := pi.Run(ctx, pi.Options{
		Command: b.command, Cwd: t.cwd, Prompt: prompt, SessionID: t.sid, Sandbox: b.sandbox, Model: b.model, Env: t.env,
	})
	if err != nil {
		return jobTurn{}, err
	}
	return finishTurn(t, res.SessionID, res.Response, res.StopReason, onSession, jobTurn{
		CostUSD: res.CostUSD,
		Model:   res.Model,
		Usage:   unknownUsage(piProtocol),
	}), nil
}

func (piBackend) reconnect(context.Context, string, string) error { return nil }
func (piBackend) protocol() string                                { return piProtocol }

// commandBackend 는 세션이 없는 일회성 CLI 다. 이어 가기는 원래 요청을 다시 보내는 방식뿐이다.
type commandBackend struct{ card agents.Card }

func (b commandBackend) turn(ctx context.Context, t *agyTurn, prompt string, _ func(string)) (jobTurn, error) {
	args := append([]string{}, b.card.Executor.Command[1:]...)
	useStdin := b.card.Executor.PromptMode == "stdin"
	if !useStdin {
		args = append(args, prompt)
	}
	cmd := exec.CommandContext(ctx, b.card.Executor.Command[0], args...)
	turnwatch.IsolateCommand(cmd)
	cmd.Dir = t.cwd
	if len(t.env) > 0 {
		cmd.Env = append(os.Environ(), t.env...) // 리뷰 임시 폴더를 연다(#96)
	}
	if useStdin {
		cmd.Stdin = strings.NewReader(prompt)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return jobTurn{}, fmt.Errorf("%s: %w (%s)", b.card.ID, err, strings.TrimSpace(stderr.String()))
	}
	return jobTurn{
		TurnResult: acp.TurnResult{Response: strings.TrimSpace(stdout.String()), StopReason: "end_turn", ToolCalls: []string{}},
		Usage:      unknownUsage("CLI-oneshot"),
	}, nil
}

func (commandBackend) reconnect(context.Context, string, string) error { return nil }
func (commandBackend) protocol() string                                { return "CLI-oneshot" }

// finishTurn 은 세션 ID 를 확정해 onSession 에 알리고 공통 턴 결과를 만든다
func finishTurn(t *agyTurn, sid, response, stop string, onSession func(string), extra jobTurn) jobTurn {
	if sid == "" {
		sid = t.sid
	}
	if sid != "" && onSession != nil {
		onSession(sid)
	}
	if stop == "" {
		stop = "end_turn"
	}
	extra.TurnResult = acp.TurnResult{SessionID: sid, Response: response, StopReason: stop, ToolCalls: []string{}}
	return extra
}

// readOnlyJob 은 작업이 읽기 전용으로 시작됐는지 본다. 다른 실행기로 넘길 때 같은 쓰기 권한을 고르는 기준이다.
func readOnlyJob(job board.TaskJob) bool {
	return job.ReadOnly || job.Sandbox == "read-only" || job.PermissionMode == "plan" || job.Mode == "plan"
}

// backendFor 는 에이전트 ID 와 저장된 작업 명세로 실행기를 만든다. 재시작 복구와 대체 에이전트 넘김이 쓴다.
// 돌려주는 mode 는 명명 세션에 저장하는 실행기별 모드(ACP 모드·Codex/Pi 샌드박스·Claude 권한)다.
// 명세에 그 실행기 값이 없으면(다른 실행기에서 넘어온 경우) 원래 작업의 읽기 전용 여부로 정한다.
func (d *Dispatcher) backendFor(agentID string, job board.TaskJob) (jobBackend, string, error) {
	readOnly := readOnlyJob(job)
	if agentID == "agy" {
		pool, err := d.pool()
		return acpBackend{pool: pool}, acpModeFor(job, readOnly), err
	}
	card, ok := agents.Find(agentID)
	if !ok || !card.Executable || card.Executor == nil || len(card.Executor.Command) == 0 {
		return nil, "", fmt.Errorf("실행 가능한 에이전트 %q 를 찾을 수 없음", agentID)
	}
	switch card.Executor.Type {
	case "acp":
		return acpBackend{pool: d.getExtraPool(card)}, acpModeFor(job, readOnly), nil
	case "codex":
		sandbox := sandboxFor(job.Sandbox, readOnly, true)
		command, err := codexCommand(agents.Cards(), agentID)
		return codexBackend{target: agentID, sandbox: sandbox, command: command}, sandbox, err
	case "claude":
		mode := job.PermissionMode
		if mode == "" {
			mode = "acceptEdits"
			if readOnly {
				mode = claude.DefaultPermissionMode
			}
		}
		return claudeBackend{mode: mode}, mode, nil
	case "pi":
		sandbox := sandboxFor(job.Sandbox, readOnly, false)
		return piBackend{command: card.Executor.Command, sandbox: sandbox, model: job.Model}, sandbox, nil
	case "command":
		return commandBackend{card: card}, "", nil
	}
	return nil, "", fmt.Errorf("지원하지 않는 executor.type %q (에이전트: %s)", card.Executor.Type, agentID)
}

func acpModeFor(job board.TaskJob, readOnly bool) string {
	if job.Mode == "" && readOnly {
		return "plan"
	}
	return job.Mode
}

func unknownUsage(source string) *board.UsageMetrics {
	return &board.UsageMetrics{
		ContextStatus: board.MetricUnknown,
		AccountStatus: board.MetricUnknown,
		Source:        source,
		ObservedAt:    float64(time.Now().UnixNano()) / 1e9,
	}
}

func codexUsageToBoard(u *codex.Usage) *board.UsageMetrics {
	out := unknownUsage("codex")
	if u == nil {
		return out
	}
	if u.Source != "" {
		out.Source = u.Source
	}
	if u.ContextUsedPercent != nil {
		used := *u.ContextUsedPercent
		rem := 100.0 - used
		if rem < 0 {
			rem = 0
		}
		out.ContextStatus = board.MetricKnown
		out.ContextUsedTokens = u.ContextUsedTokens
		out.ContextWindowTokens = u.ContextWindowTokens
		out.ContextUsedPercent = &used
		out.ContextRemainingPercent = &rem
	}
	if u.AccountUsedPercent != nil {
		used := *u.AccountUsedPercent
		out.AccountStatus = board.MetricKnown
		out.AccountUsedPercent = &used
		out.AccountResetsAt = u.AccountResetsAt
	}
	return out
}

// sandboxFor 는 저장된 샌드박스를 쓰고, 없으면 쓰기 의도로 정한다. Pi 는 danger-full-access 를 쓰지 않는다.
func sandboxFor(stored string, readOnly, allowDanger bool) string {
	switch {
	case stored == "danger-full-access" && !allowDanger:
		return "workspace-write"
	case stored != "":
		return stored
	case readOnly:
		return "read-only"
	}
	return "workspace-write"
}
