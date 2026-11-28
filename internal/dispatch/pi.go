package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/LeeYudok/dok3-orchestrator/internal/agents"
	"github.com/LeeYudok/dok3-orchestrator/internal/pi"
)

// PiDelegateResult 는 Pi 에이전트 위임 결과다.
type PiDelegateResult struct {
	Agent        string  `json:"agent"`
	Protocol     string  `json:"protocol"`
	SessionID    string  `json:"session_id"`
	SessionName  string  `json:"session_name,omitempty"`
	TaskID       string  `json:"task_id,omitempty"`
	Sandbox      string  `json:"sandbox"`
	Model        string  `json:"model,omitempty"`
	Response     string  `json:"response"`
	StopReason   string  `json:"stop_reason,omitempty"`
	CostUSD      float64 `json:"cost_usd,omitempty"`
	Recovered    bool    `json:"recovered,omitempty"`
	BoardWarning string  `json:"board_warning,omitempty"`
	Async        bool    `json:"async,omitempty"`
}

const piProtocol = "Pi-print-json"

type piTurn struct {
	agentID, from, cwd, sandbox, model, prompt, sid, sessionName, taskID string
	command                                                              []string
}

func resolvePiSandbox(args map[string]any) string {
	if s := strArg(args, "sandbox", ""); s != "" {
		return s
	}
	pm := strArg(args, "permission_mode", "")
	mode := strArg(args, "mode", "")
	if pm == "acceptEdits" || mode == "accept-edits" || mode == "auto" {
		return "workspace-write"
	}
	return pi.DefaultSandbox
}

func deterministicPiSessionID(agentID, sessionName, cwd, taskID string) string {
	if sessionName != "" {
		sum := sha256.Sum256([]byte(agentID + "\x00" + sessionName + "\x00" + cwd))
		return fmt.Sprintf("a2a-%s-%s", agentID, hex.EncodeToString(sum[:])[:12])
	}
	return fmt.Sprintf("a2a-%s-%s", agentID, taskID)
}

func (d *Dispatcher) callDelegatePi(ctx context.Context, card agents.Card, args map[string]any) (PiDelegateResult, error) {
	sessionName := strArg(args, "session_name", "")
	sid, cwd := d.resolveAgentSession(card.ID, args, "session_id")
	sandbox := resolvePiSandbox(args)
	model := strArg(args, "model", "")
	if sid == "" && sessionName != "" && strArg(args, "worktree_base", "") == "" {
		sid = deterministicPiSessionID(card.ID, sessionName, cwd, "")
		_, _ = d.Board.UpsertSession(sessionName, card.ID, sid, cwd, sandbox, model)
	}
	turn := piTurn{
		agentID:     card.ID,
		from:        d.caller(args),
		cwd:         cwd,
		sandbox:     sandbox,
		model:       model,
		prompt:      strArg(args, "prompt", ""),
		sid:         sid,
		sessionName: sessionName,
		command:     card.Executor.Command,
	}
	msg, err := d.startDelegation(ctx, args, &turn.cwd, turn.from, turn.agentID, turn.prompt, turn.sid)
	if err != nil {
		return PiDelegateResult{}, err
	}
	turn.taskID = msg.TaskID
	if turn.sid == "" {
		turn.sid = deterministicPiSessionID(card.ID, sessionName, turn.cwd, turn.taskID)
		if sessionName != "" {
			_, _ = d.Board.UpsertSession(sessionName, card.ID, turn.sid, turn.cwd, sandbox, model)
		}
	}
	if !boolArg(args, "async", false) {
		return d.executePiTurn(ctx, turn)
	}
	d.asyncWG.Add(1)
	go func() {
		defer d.asyncWG.Done()
		actx, cancel := d.asyncContext()
		defer cancel()
		_, _ = d.executePiTurn(actx, turn)
	}()
	return PiDelegateResult{
		Agent:       turn.agentID,
		Protocol:    piProtocol,
		SessionID:   turn.sid,
		SessionName: turn.sessionName,
		TaskID:      turn.taskID,
		Sandbox:     turn.sandbox,
		Model:       turn.model,
		Async:       true,
	}, nil
}

func (d *Dispatcher) executePiTurn(ctx context.Context, t piTurn) (PiDelegateResult, error) {
	stopHeartbeat := d.keepDelegationAlive(ctx, t.taskID)
	defer stopHeartbeat()
	release, err := d.guardCheckout(t.cwd, t.from, t.agentID, t.prompt, t.taskID, t.sid)
	if err != nil {
		return PiDelegateResult{}, err
	}
	defer release()
	opts := pi.Options{
		Command:   t.command,
		Cwd:       t.cwd,
		Prompt:    t.prompt,
		SessionID: t.sid,
		Sandbox:   t.sandbox,
		Model:     t.model,
	}
	res, err := pi.Run(ctx, opts)
	recovered := false
	if err != nil && ctx.Err() == nil && opts.SessionID != "" {
		opts.Prompt = "이전 실행이 중간에 종료되었습니다. 지금까지 진행한 작업 상태를 확인하고 이어서 완료하세요.\n\n원래 지시:\n" + t.prompt
		if retryRes, retryErr := pi.Run(ctx, opts); retryErr == nil {
			res = retryRes
			err = nil
			recovered = true
		} else {
			err = retryErr
		}
	}
	if err != nil {
		_, _ = d.Board.UpsertTask(t.from, t.agentID, t.prompt, "failed", t.taskID, t.sid)
		return PiDelegateResult{}, err
	}
	finalSID := res.SessionID
	if finalSID == "" {
		finalSID = t.sid
	}
	if t.sessionName != "" && finalSID != "" {
		_, _ = d.Board.UpsertSession(t.sessionName, t.agentID, finalSID, t.cwd, t.sandbox, res.Model)
	}
	warning := ""
	if _, err := d.Board.CompleteDelegation(t.agentID, t.from, res.Response, t.taskID, finalSID); err != nil {
		warning = err.Error()
	}
	return PiDelegateResult{
		Agent:        t.agentID,
		Protocol:     piProtocol,
		SessionID:    finalSID,
		SessionName:  t.sessionName,
		TaskID:       t.taskID,
		Sandbox:      t.sandbox,
		Model:        res.Model,
		Response:     res.Response,
		StopReason:   res.StopReason,
		CostUSD:      res.CostUSD,
		Recovered:    recovered,
		BoardWarning: warning,
	}, nil
}
