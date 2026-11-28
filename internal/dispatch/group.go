package dispatch

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/LeeYudok/dok3-orchestrator/internal/agents"
	"github.com/LeeYudok/dok3-orchestrator/internal/board"
)

type groupContextKey struct{}
type groupMember struct {
	id    string
	index int
}

type GroupResult struct {
	Group board.DelegationGroup `json:"group"`
	Tasks []board.Task          `json:"tasks"`
}

func (d *Dispatcher) callGroupStatus(args map[string]any) (GroupResult, error) {
	group, tasks, err := d.Board.Group(strArg(args, "group_id", ""))
	return GroupResult{Group: group, Tasks: tasks}, err
}

func (d *Dispatcher) callDelegateGroup(ctx context.Context, args map[string]any) (GroupResult, error) {
	ids := strSliceArg(args, "agents")
	prompt := strArg(args, "prompt", "")
	if len(ids) < 2 || len(ids) > 16 || prompt == "" {
		return GroupResult{}, fmt.Errorf("group requires 2 to 16 agents and a prompt")
	}
	for _, id := range ids {
		card, ok := agents.Find(id)
		if !ok || !card.Executable {
			return GroupResult{}, fmt.Errorf("agent %q has no executable card", id)
		}
	}
	cwd := strArg(args, "cwd", d.DefaultCwd)
	base := strArg(args, "worktree_base", "HEAD")
	commit, err := gitWorktree(ctx, cwd, "rev-parse", "--verify", "--end-of-options", base+"^{commit}")
	if err != nil {
		return GroupResult{}, err
	}
	group, err := d.Board.CreateGroup(commit, ids)
	if err != nil {
		return GroupResult{}, err
	}
	return d.runGroup(ctx, group, args, cwd, prompt)
}

func (d *Dispatcher) runGroup(ctx context.Context, group board.DelegationGroup, args map[string]any, cwd, prompt string) (GroupResult, error) {
	var workers sync.WaitGroup
	saveErrors := make([]error, len(group.Members))
	for i, member := range group.Members {
		workers.Add(1)
		go func() {
			defer workers.Done()
			workerCtx := context.WithValue(ctx, groupContextKey{}, groupMember{id: group.ID, index: i})
			result, err := d.callDelegateAgent(workerCtx, map[string]any{
				"agent_id": member.Agent, "prompt": prompt, "cwd": cwd, "worktree_base": group.BaseCommit,
				"sandbox": strArg(args, "sandbox", ""), "permission_mode": strArg(args, "permission_mode", ""),
				"mode": strArg(args, "mode", ""), "from_agent": d.caller(args),
			})
			message := ""
			if err != nil {
				message = err.Error()
			}
			if err == nil {
				message = delegationWarning(result)
			}
			saveErrors[i] = d.Board.CompleteGroupMember(group.ID, i, message)
		}()
	}
	workers.Wait()
	result, err := d.callGroupStatus(map[string]any{"group_id": group.ID})
	return result, errors.Join(err, errors.Join(saveErrors...))
}

func delegationWarning(result any) string {
	switch result := result.(type) {
	case CodexDelegateResult:
		return result.BoardWarning
	case ClaudeDelegateResult:
		return result.BoardWarning
	case AgyDelegateResult:
		return result.BoardWarning
	case PiDelegateResult:
		return result.BoardWarning
	case CommandDelegateResult:
		return result.BoardWarning
	default:
		return ""
	}
}
