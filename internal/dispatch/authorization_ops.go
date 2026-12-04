package dispatch

import (
	"context"
	"errors"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

func (d *Dispatcher) callAuthenticatedDelegation(ctx context.Context, agentID, name string, args map[string]any) (any, error) {
	if !matchesPrincipal(args, "from_agent", agentID) {
		return nil, ErrToolForbidden
	}
	if base, ok := optionalString(args, "worktree_base"); !ok || base != "" {
		return nil, ErrToolForbidden
	}
	for _, key := range []string{"session_id", "session_name", "thread_id"} {
		ref, ok := optionalString(args, key)
		if !ok {
			return nil, ErrToolForbidden
		}
		if ref != "" {
			ownedByOther, err := d.Board.SessionOwnedByOther(agentID, ref)
			if err != nil {
				return nil, err
			}
			if ownedByOther {
				return nil, ErrToolForbidden
			}
		}
	}
	if target := delegationTarget(name, args); target != "" {
		if _, registered := agents.Find(target); !registered {
			return nil, ErrToolForbidden
		}
	}
	callCtx := WithPrivilegedActor(ctx, "")
	if d.isActiveCoordinator(agentID) {
		callCtx = WithPrivilegedActor(ctx, agentID)
	}
	return d.callTool(callCtx, name, withToolArg(args, "from_agent", agentID))
}

func delegationTarget(name string, args map[string]any) string {
	switch name {
	case "a2a_delegate_to_agent":
		return strArg(args, "agent_id", "")
	case "a2a_delegate_to_codex":
		return strArg(args, "agent", "codex")
	case "a2a_delegate_to_claude":
		return "claude"
	case "acp_delegate_to_agy":
		return "agy"
	default:
		return ""
	}
}

func (d *Dispatcher) callAuthenticatedSessionControl(agentID string, args map[string]any) (any, error) {
	action, validAction := optionalString(args, "action")
	target, validTarget := optionalString(args, "session")
	if !validAction || !validTarget || target == "" || (action != "cancel" && action != "close") {
		return nil, ErrToolForbidden
	}
	allowed, err := d.Board.HasSessionAccess(agentID, target)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, ErrToolForbidden
	}
	return d.callSessionControl(args)
}

func (d *Dispatcher) callAuthenticatedCheckpoint(ctx context.Context, agentID, name string, args map[string]any) (any, error) {
	taskID, validTask := optionalString(args, "task_id")
	if !validTask || taskID == "" || !matchesPrincipal(args, "from_agent", agentID) {
		return nil, ErrToolForbidden
	}
	task, err := d.Board.GetTask(taskID)
	if errors.Is(err, board.ErrTaskNotFound) {
		return nil, ErrToolForbidden
	}
	if err != nil {
		return nil, err
	}
	if !taskParticipant(task, agentID) {
		return nil, ErrToolForbidden
	}
	res, err := d.callTool(ctx, name, withToolArg(args, "from_agent", agentID))
	if err != nil {
		return nil, err
	}
	if restored, ok := res.(board.Task); ok {
		return sanitizedTask(restored, agentID), nil
	}
	return res, nil
}
