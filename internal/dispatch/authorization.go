package dispatch

import (
	"context"
	"errors"
	"maps"
	"os"
	"regexp"
	"slices"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/identity"
)

// ErrToolForbidden reports that an authenticated principal cannot use a tool or resource.
var ErrToolForbidden = errors.New("tool or resource not authorized")

var errAgentBoardUnavailable = errors.New("board operation unavailable")

var authenticatedSessionID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

func (d *Dispatcher) callAuthenticatedTool(ctx context.Context, principal identity.Principal, name string, args map[string]any) (any, error) {
	if !authenticatedSessionID.MatchString(principal.SessionID) {
		d.recordAudit(principal, "authz.denied", name, "denied", 0, "invalid session id")
		return nil, ErrToolForbidden
	}
	agentID := principal.AgentID
	switch principal.Role {
	case identity.RoleAdmin:
		if agentID == agents.User {
			res, err := d.callOperatorTool(WithPrivilegedActor(ctx, agentID), principal, name, args)
			if errors.Is(err, ErrToolForbidden) {
				d.recordAudit(principal, "authz.denied", name, "denied", 0, "operator tool policy")
			}
			return res, err
		}
	case identity.RoleAgent:
		if _, registered := agents.Find(agentID); registered {
			res, err := d.callAgentTool(ctx, principal, name, args)
			if errors.Is(err, ErrToolForbidden) {
				d.recordAudit(principal, "authz.denied", name, "denied", 0, "agent tool policy")
			}
			return res, redactFilesystemError(err)
		}
	}
	d.recordAudit(principal, "authz.denied", name, "denied", 0, "unregistered or invalid principal")
	return nil, ErrToolForbidden
}

func redactFilesystemError(err error) error {
	var pathError *os.PathError
	var linkError *os.LinkError
	if errors.As(err, &pathError) || errors.As(err, &linkError) {
		return errAgentBoardUnavailable
	}
	return err
}

func (d *Dispatcher) callOperatorTool(ctx context.Context, principal identity.Principal, name string, args map[string]any) (any, error) {
	switch name {
	case "a2a_pool":
		return d.CallPool(args, agents.User)
	case "a2a_coordinator_lease":
		return d.callAuthenticatedCoordinator(ctx, principal, args)
	case "a2a_agent_role":
		return d.callAuthenticatedRole(ctx, principal, args)
	case "a2a_receive_messages":
		if _, specified := args["agent_id"]; !specified {
			args = withToolArg(args, "agent_id", agents.User)
		}
	case "a2a_send_message", "a2a_delegate_group", "a2a_delegate_to_agent", "a2a_delegate_to_codex",
		"a2a_delegate_to_claude", "acp_delegate_to_agy", "a2a_restore_checkpoint":
		if !matchesPrincipal(args, "from_agent", agents.User) {
			return nil, ErrToolForbidden
		}
		args = withToolArg(args, "from_agent", agents.User)
	}
	return d.callTool(ctx, name, args)
}

func (d *Dispatcher) callAgentTool(ctx context.Context, principal identity.Principal, name string, args map[string]any) (any, error) {
	agentID := principal.AgentID
	switch name {
	case "a2a_send_message":
		return d.sendAuthenticatedMessage(ctx, agentID, args)
	case "a2a_receive_messages":
		if !matchesPrincipal(args, "agent_id", agentID) {
			return nil, ErrToolForbidden
		}
		return d.callTool(ctx, name, withToolArg(args, "agent_id", agentID))
	case "a2a_task_status":
		return d.callAuthenticatedTaskStatus(ctx, agentID, args)
	case "a2a_delegate_to_agent", "acp_delegate_to_agy", "a2a_delegate_to_codex", "a2a_delegate_to_claude":
		return d.callAuthenticatedDelegation(ctx, agentID, name, args)
	case "acp_session_control":
		return d.callAuthenticatedSessionControl(agentID, args)
	case "a2a_task_checkpoint", "a2a_restore_checkpoint":
		return d.callAuthenticatedCheckpoint(ctx, agentID, name, args)
	case "a2a_coordinator_lease":
		return d.callAuthenticatedCoordinator(ctx, principal, args)
	case "a2a_agent_role":
		return d.callAuthenticatedRole(ctx, principal, args)
	default:
		return nil, ErrToolForbidden
	}
}

func (d *Dispatcher) sendAuthenticatedMessage(ctx context.Context, agentID string, args map[string]any) (any, error) {
	to, validTo := optionalString(args, "to_agent")
	intent, validIntent := optionalString(args, "intent")
	taskID, validTaskID := optionalString(args, "task_id")
	replyTo, validReplyTo := optionalString(args, "reply_to")
	if !matchesPrincipal(args, "from_agent", agentID) || !validTo || !validTaskID || !validIntent || !validReplyTo {
		return nil, ErrToolForbidden
	}
	if to != "" && to != agents.User {
		if _, registered := agents.Find(to); !registered {
			return nil, ErrToolForbidden
		}
	}
	if to == "" && replyTo == "" {
		return nil, ErrToolForbidden
	}
	if intent == "" {
		if replyTo != "" {
			intent = "reply"
		} else {
			intent = "delegate"
		}
	}
	if !slices.Contains(intentEnum, intent) {
		return nil, ErrToolForbidden
	}
	if _, err := loadJobsConfig(); err != nil {
		return nil, err
	}
	message, err := d.Board.SendParticipantMessage(ctx, agentID, to, strArg(args, "content", ""), intent, taskID, replyTo)
	if errors.Is(err, board.ErrMessageTaskForbidden) {
		return nil, ErrToolForbidden
	}
	return message, err
}

func (d *Dispatcher) callAuthenticatedTaskStatus(ctx context.Context, agentID string, args map[string]any) (any, error) {
	taskID, validTask := optionalString(args, "task_id")
	state, validState := optionalString(args, "state")
	if !validTask || !validState {
		return nil, ErrToolForbidden
	}
	if state != "" {
		if taskID == "" || !slices.Contains(stateEnum, state) {
			return nil, ErrToolForbidden
		}
		updated, err := d.Board.UpdateParticipantTaskState(ctx, agentID, taskID, state)
		if errors.Is(err, board.ErrMessageTaskForbidden) {
			return nil, ErrToolForbidden
		}
		if err != nil {
			return nil, err
		}
		return sanitizedTask(updated, agentID), nil
	}
	if taskID == "" {
		return d.listAuthenticatedTasks(agentID)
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
	return sanitizedTask(task, agentID), nil
}

func (d *Dispatcher) listAuthenticatedTasks(agentID string) (TaskListResponse, error) {
	const listLimit = 20
	tasks, err := d.Board.ListTasks(0)
	if err != nil {
		return TaskListResponse{}, err
	}
	owned := make([]board.Task, 0, min(len(tasks), listLimit))
	for _, task := range tasks {
		if taskParticipant(task, agentID) {
			owned = append(owned, sanitizedTask(task, agentID))
			if len(owned) == listLimit {
				break
			}
		}
	}
	return TaskListResponse{Tasks: owned}, nil
}

func taskParticipant(task board.Task, agentID string) bool {
	return task.Creator == agentID || task.Assignee == agentID
}

func sanitizedTask(task board.Task, agentID string) board.Task {
	// The execution specification, session references and files are internal.
	if task.Worktree != nil {
		task.Worktree = &board.TaskWorktree{BaseCommit: task.Worktree.BaseCommit}
	}
	task.Job = nil
	task.SessionRef = ""
	task.Artifacts = []board.Artifact{}
	messages := make([]board.Message, 0, len(task.Messages))
	for _, message := range task.Messages {
		if message.FromAgent == agentID || message.ToAgent == agentID {
			messages = append(messages, message)
		}
	}
	task.Messages = messages
	return task
}

func matchesPrincipal(args map[string]any, key, agentID string) bool {
	value, specified := args[key]
	id, valid := value.(string)
	return !specified || (valid && id == agentID)
}

func optionalString(args map[string]any, key string) (string, bool) {
	value, specified := args[key]
	if !specified {
		return "", true
	}
	text, valid := value.(string)
	return text, valid
}

func withToolArg(args map[string]any, key, value string) map[string]any {
	copied := make(map[string]any, len(args)+1)
	maps.Copy(copied, args)
	copied[key] = value
	return copied
}
