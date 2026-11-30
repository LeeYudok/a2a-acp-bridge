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
	sessionName := strArg(args, "session_name", "")
	sid, cwd := d.resolveAgentSession(card.ID, args, "session_id")
	turn := agyTurn{
		from:        d.caller(args),
		cwd:         cwd,
		sid:         sid,
		prompt:      strArg(args, "prompt", ""),
		sessionName: sessionName,
		mode:        strArg(args, "mode", ""),
		model:       strArg(args, "model", ""),
	}
	msg, err := d.startDelegation(ctx, args, &turn.cwd, turn.from, card.ID, turn.prompt, turn.sid)
	if err != nil {
		return AgyDelegateResult{}, err
	}
	turn.taskID = msg.TaskID
	pool := d.getExtraPool(card)
	if !boolArg(args, "async", false) {
		return d.executeExtraACPTurn(ctx, card.ID, pool, turn)
	}
	d.asyncWG.Add(1)
	go func() {
		defer d.asyncWG.Done()
		actx, cancel := d.asyncContext()
		defer cancel()
		_, _ = d.executeExtraACPTurn(actx, card.ID, pool, turn)
	}()
	return AgyDelegateResult{
		Agent:       card.ID,
		Protocol:    agyProtocol,
		SessionID:   turn.sid,
		SessionName: turn.sessionName,
		TaskID:      turn.taskID,
		StopReason:  "queued",
		ToolCalls:   []string{},
		Async:       true,
	}, nil
}

func (d *Dispatcher) executeExtraACPTurn(ctx context.Context, agentID string, pool *acp.SessionPool, t agyTurn) (AgyDelegateResult, error) {
	stopHeartbeat := d.keepDelegationAlive(ctx, t.taskID)
	defer stopHeartbeat()
	release, err := d.guardCheckout(t.cwd, t.from, agentID, t.prompt, t.taskID, t.sid)
	if err != nil {
		return AgyDelegateResult{}, err
	}
	defer release()
	res, err := pool.PromptNotify(ctx, t.cwd, t.prompt, t.sid, t.mode, t.model, func(sid string) {
		// 턴 시작 전에 세션 ID 를 기록해, 실행 중에도 작업 ID 로 ACP 세션을 찾을 수 있게 한다(#58).
		_, _ = d.Board.UpsertTask(t.from, agentID, t.prompt, "", t.taskID, sid)
	})
	if err != nil {
		_, _ = d.Board.UpsertTask(t.from, agentID, t.prompt, "failed", t.taskID, t.sid)
		return AgyDelegateResult{}, err
	}
	if t.sessionName != "" {
		_, _ = d.Board.UpsertSession(t.sessionName, agentID, res.SessionID, t.cwd, t.mode, t.model)
	}
	warning := ""
	finish := d.Board.CompleteDelegation
	if res.StopReason == "cancelled" {
		finish = d.Board.CancelDelegation // 취소된 턴은 성공 완료와 구분한다(#59)
	}
	if _, err := finish(agentID, t.from, res.Response, t.taskID, res.SessionID); err != nil {
		warning = err.Error()
	}
	return AgyDelegateResult{
		Agent:         agentID,
		Protocol:      agyProtocol,
		SessionID:     res.SessionID,
		SessionName:   t.sessionName,
		TaskID:        t.taskID,
		Response:      res.Response,
		ToolCalls:     res.ToolCalls,
		StopReason:    res.StopReason,
		ReusedProcess: res.ReusedProcess,
		BoardWarning:  warning,
	}, nil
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
