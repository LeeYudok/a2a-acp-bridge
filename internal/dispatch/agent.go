package dispatch

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os/exec"
	"strings"

	"github.com/LeeYudok/dok3-orchestrator/internal/acp"
	"github.com/LeeYudok/dok3-orchestrator/internal/agents"
)

// CommandDelegateResult 는 범용 CLI 명령 위임 결과다.
type CommandDelegateResult struct {
	Agent        string `json:"agent"`
	Protocol     string `json:"protocol"`
	TaskID       string `json:"task_id,omitempty"`
	Response     string `json:"response"`
	BoardWarning string `json:"board_warning,omitempty"`
	Async        bool   `json:"async,omitempty"`
}

func (d *Dispatcher) callDelegateAgent(ctx context.Context, args map[string]any) (any, error) {
	agentID := strArg(args, "agent_id", "")
	if agentID == "" {
		return nil, fmt.Errorf("a2a_delegate_to_agent: agent_id 가 필요합니다")
	}
	card, ok := agents.Find(agentID)
	if !ok {
		return nil, fmt.Errorf("등록되지 않은 에이전트 ID: %s", agentID)
	}
	if !card.Executable || card.Executor == nil || len(card.Executor.Command) == 0 {
		return nil, fmt.Errorf("에이전트 %q 에 실행 가능한 executor 가 설정되지 않았습니다", agentID)
	}
	if card.Executor.Type != "acp" && usesJobOptions(args) {
		return nil, fmt.Errorf("verify·resume=session·hold_lease 는 ACP 에이전트에서만 지원합니다 (에이전트: %s, executor: %s)", agentID, card.Executor.Type)
	}
	switch card.Executor.Type {
	case "pi":
		return d.callDelegatePi(ctx, card, args)
	case "codex":
		args = maps.Clone(args)
		args["agent"] = card.ID
		return d.callDelegateCodex(ctx, args)
	case "claude":
		return d.callDelegateClaude(ctx, args)
	case "acp":
		if card.ID == "agy" {
			return d.callDelegateAgy(ctx, args)
		}
		return d.callDelegateExtraACP(ctx, card, args)
	case "command":
		return d.callDelegateCommand(ctx, card, args)
	default:
		return nil, fmt.Errorf("지원하지 않는 executor.type %q (에이전트: %s)", card.Executor.Type, agentID)
	}
}

func (d *Dispatcher) getExtraPool(card agents.Card) *acp.SessionPool {
	d.extraPoolsMu.Lock()
	defer d.extraPoolsMu.Unlock()
	if d.extraPools == nil {
		d.extraPools = make(map[string]*acp.SessionPool)
	}
	if p, ok := d.extraPools[card.ID]; ok {
		return p
	}
	p := acp.NewSessionPool(card.Executor.Command)
	d.extraPools[card.ID] = p
	return p
}

func (d *Dispatcher) callDelegateExtraACP(ctx context.Context, card agents.Card, args map[string]any) (AgyDelegateResult, error) {
	return d.delegateACP(ctx, card.ID, d.getExtraPool(card), args)
}

func (d *Dispatcher) callDelegateCommand(ctx context.Context, card agents.Card, args map[string]any) (CommandDelegateResult, error) {
	from := d.caller(args)
	prompt := strArg(args, "prompt", "")
	cwd := strArg(args, "cwd", d.DefaultCwd)
	msg, err := d.startDelegation(ctx, args, &cwd, from, card.ID, prompt, "")
	if err != nil {
		return CommandDelegateResult{}, err
	}
	run := func(runCtx context.Context) (CommandDelegateResult, error) {
		stopHeartbeat := d.keepDelegationAlive(runCtx, msg.TaskID)
		defer stopHeartbeat()
		release, err := d.guardCheckout(cwd, from, card.ID, prompt, msg.TaskID, "")
		if err != nil {
			return CommandDelegateResult{}, err
		}
		defer release()
		cmdArgs := append([]string{}, card.Executor.Command[1:]...)
		useStdin := card.Executor.PromptMode == "stdin"
		if !useStdin {
			cmdArgs = append(cmdArgs, prompt)
		}
		cmd := exec.CommandContext(runCtx, card.Executor.Command[0], cmdArgs...)
		cmd.Dir = cwd
		if useStdin {
			cmd.Stdin = strings.NewReader(prompt)
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			_, _ = d.Board.UpsertTask(from, card.ID, prompt, "failed", msg.TaskID, "")
			return CommandDelegateResult{}, fmt.Errorf("%s: %w (%s)", card.ID, err, strings.TrimSpace(stderr.String()))
		}
		resp := strings.TrimSpace(stdout.String())
		warning := ""
		if _, err := d.Board.CompleteDelegation(card.ID, from, resp, msg.TaskID, ""); err != nil {
			warning = err.Error()
		}
		return CommandDelegateResult{Agent: card.ID, Protocol: "CLI-oneshot", TaskID: msg.TaskID, Response: resp, BoardWarning: warning}, nil
	}
	if !boolArg(args, "async", false) {
		return run(ctx)
	}
	d.asyncWG.Add(1)
	go func() {
		defer d.asyncWG.Done()
		actx, cancel := d.asyncContext()
		defer cancel()
		_, _ = run(actx)
	}()
	return CommandDelegateResult{Agent: card.ID, Protocol: "CLI-oneshot", TaskID: msg.TaskID, Async: true}, nil
}

// usesJobOptions 는 ACP 작업 관리 옵션(#60)을 실제로 켰는지 본다. 기본값(manual·false·빈 값)은 무시한다.
func usesJobOptions(args map[string]any) bool {
	return strArg(args, "verify", "") != "" || strArg(args, "resume", "manual") != "manual" || boolArg(args, "hold_lease", false)
}
