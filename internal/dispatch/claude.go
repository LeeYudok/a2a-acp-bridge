package dispatch

import (
	"context"
	"fmt"
	"slices"

	"github.com/LeeYudok/dok3orchestrator/internal/claude"
)

// ClaudeDelegateResult 는 a2a_delegate_to_claude 응답이다
type ClaudeDelegateResult struct {
	Agent          string              `json:"agent"`
	Protocol       string              `json:"protocol"`
	SessionID      string              `json:"session_id"`
	SessionName    string              `json:"session_name,omitempty"`
	TaskID         string              `json:"task_id,omitempty"`
	GroupID        string              `json:"group_id,omitempty"`
	ReviewGroup    *ReviewGroupSummary `json:"review_group,omitempty"`
	PermissionMode string              `json:"permission_mode"`
	Response       string              `json:"response"`
	StopReason     string              `json:"stop_reason,omitempty"`
	CostUSD        float64             `json:"cost_usd,omitempty"`
	BoardWarning   string              `json:"board_warning,omitempty"`
	Async          bool                `json:"async,omitempty"`
}

const claudeProtocol = "Claude-Code-print-json"

func (d *Dispatcher) callDelegateClaude(ctx context.Context, args map[string]any) (ClaudeDelegateResult, error) {
	sessionName := strArg(args, "session_name", "")
	sid, cwd := d.resolveAgentSession("claude", args, "session_id")
	mode := strArg(args, "permission_mode", claude.DefaultPermissionMode)
	if !slices.Contains(claude.PermissionModes, mode) {
		return ClaudeDelegateResult{}, fmt.Errorf("permission_mode 는 %v 중 하나여야 합니다: %s", claude.PermissionModes, mode)
	}
	t := agyTurn{from: d.caller(args), cwd: cwd, sid: sid, prompt: strArg(args, "prompt", ""), sessionName: sessionName, mode: mode}
	res, err := d.startJob(ctx, args, "claude", claudeBackend{mode: mode}, t, jobExtra{permissionMode: mode})
	return ClaudeDelegateResult{
		Agent: res.Agent, Protocol: res.Protocol, SessionID: res.SessionID, SessionName: res.SessionName, TaskID: res.TaskID,
		GroupID: res.GroupID, ReviewGroup: res.ReviewGroup,
		PermissionMode: modeIf(res.Agent == "claude", mode), BoardWarning: res.BoardWarning, Response: res.Response, StopReason: res.StopReason,
		CostUSD: res.extra.CostUSD, Async: res.Async,
	}, err
}
