package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/pi"
)

// PiDelegateResult 는 Pi 에이전트 위임 결과다.
type PiDelegateResult struct {
	Agent        string              `json:"agent"`
	Protocol     string              `json:"protocol"`
	SessionID    string              `json:"session_id"`
	SessionName  string              `json:"session_name,omitempty"`
	TaskID       string              `json:"task_id,omitempty"`
	GroupID      string              `json:"group_id,omitempty"`
	ReviewGroup  *ReviewGroupSummary `json:"review_group,omitempty"`
	Sandbox      string              `json:"sandbox"`
	Model        string              `json:"model,omitempty"`
	Response     string              `json:"response"`
	StopReason   string              `json:"stop_reason,omitempty"`
	CostUSD      float64             `json:"cost_usd,omitempty"`
	Recovered    bool                `json:"recovered,omitempty"`
	BoardWarning string              `json:"board_warning,omitempty"`
	Async        bool                `json:"async,omitempty"`
}

const piProtocol = "Pi-print-json"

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
	t := agyTurn{from: d.caller(args), cwd: cwd, sid: sid, prompt: strArg(args, "prompt", ""), sessionName: sessionName, mode: sandbox, model: model}
	backend := piBackend{command: card.Executor.Command, sandbox: sandbox, model: model}
	res, err := d.startJob(ctx, args, card.ID, backend, t, jobExtra{sandbox: sandbox, piSession: true})
	resModel := res.extra.Model
	if resModel == "" {
		resModel = model
	}
	return PiDelegateResult{
		Agent: res.Agent, Protocol: res.Protocol, SessionID: res.SessionID, SessionName: res.SessionName, TaskID: res.TaskID,
		GroupID: res.GroupID, ReviewGroup: res.ReviewGroup,
		Sandbox: modeIf(res.Agent == card.ID, sandbox), Model: resModel, Response: res.Response, StopReason: res.StopReason, CostUSD: res.extra.CostUSD,
		Recovered: res.recovered, BoardWarning: res.BoardWarning, Async: res.Async,
	}, err
}
