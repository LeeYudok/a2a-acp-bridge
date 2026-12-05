package dispatch

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

type groupContextKey struct{}
type groupMember struct {
	id    string
	index int
}

type GroupResult struct {
	Group      board.DelegationGroup `json:"group"`
	Tasks      []board.Task          `json:"tasks"`
	Quorum     int                   `json:"quorum"`
	Succeeded  int                   `json:"succeeded"`
	Failed     int                   `json:"failed"`
	Pending    int                   `json:"pending"`
	QuorumMet  bool                  `json:"quorum_met"`
	Diverged   bool                  `json:"diverged,omitempty"`
	Escalation string                `json:"escalation,omitempty"`
	Warning    string                `json:"warning,omitempty"`
	FreeSlots  *SlotSummary          `json:"free_slots,omitempty"`
}

func (d *Dispatcher) callGroupStatus(args map[string]any) (GroupResult, error) {
	group, tasks, err := d.Board.Group(strArg(args, "group_id", ""))
	if err != nil {
		return GroupResult{}, err
	}
	summary := summarizeReviewGroup(group, tasks)
	res := GroupResult{
		Group:      group,
		Tasks:      tasks,
		Quorum:     summary.Quorum,
		Succeeded:  summary.Succeeded,
		Failed:     summary.Failed,
		Pending:    summary.Pending,
		QuorumMet:  summary.QuorumMet,
		Diverged:   summary.Diverged,
		Escalation: summary.Escalation,
		FreeSlots:  d.slotSummary(),
	}
	res.Warning = joinWarnings(groupQuorumWarning(res), summary.Escalation)
	return res, nil
}

func (d *Dispatcher) callDelegateGroup(ctx context.Context, args map[string]any) (GroupResult, error) {
	ids := strSliceArg(args, "agents")
	prompt := strArg(args, "prompt", "")
	if len(ids) < 2 || len(ids) > 16 || prompt == "" {
		return GroupResult{}, fmt.Errorf("group requires 2 to 16 agents and a prompt")
	}
	cfg, err := loadJobsConfig()
	if err != nil {
		return GroupResult{}, err
	}
	quorum := min(cfg.reviewQuorum(), len(ids))
	if v, ok := args["quorum"]; ok && v != nil {
		n, qerr := poolInt(v, "quorum")
		if qerr != nil {
			return GroupResult{}, qerr
		}
		if n < 1 || n > len(ids) {
			return GroupResult{}, fmt.Errorf("quorum 은 1~%d 이어야 합니다: %d", len(ids), n)
		}
		quorum = n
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
	group, err := d.Board.CreateGroup(commit, ids, quorum)
	if err != nil {
		return GroupResult{}, err
	}
	res, _, runErr := d.runGroupMembers(ctx, group, args, cwd, prompt, true)
	return res, runErr
}

func (d *Dispatcher) runGroupMembers(
	ctx context.Context, group board.DelegationGroup, args map[string]any, cwd, prompt string, useWorktree bool,
) (GroupResult, any, error) {
	var workers sync.WaitGroup
	saveErrors := make([]error, len(group.Members))
	async := boolArg(args, "async", false)
	mission := boolArg(args, "mission", false)
	results := make([]any, len(group.Members))
	for i, member := range group.Members {
		workers.Add(1)
		go func() {
			defer workers.Done()
			workerCtx := context.WithValue(ctx, groupContextKey{}, groupMember{id: group.ID, index: i})
			callArgs := d.buildGroupMemberArgs(group, member.Agent, args, cwd, prompt, mission)
			if !useWorktree || group.BaseCommit == "" {
				delete(callArgs, "worktree_base")
			}
			result, err := d.callDelegateAgent(workerCtx, callArgs)
			results[i] = result
			if async && err == nil {
				return
			}
			warning, failure := "", ""
			if err != nil {
				failure = err.Error()
			} else {
				warning = delegationWarning(result)
			}
			saveErrors[i] = d.Board.CompleteGroupMember(group.ID, i, warning, failure)
		}()
	}
	workers.Wait()
	res, err := d.callGroupStatus(map[string]any{"group_id": group.ID})
	var primary any
	if len(results) > 0 {
		primary = results[0]
	}
	return res, primary, errors.Join(err, errors.Join(saveErrors...))
}

func (d *Dispatcher) buildGroupMemberArgs(group board.DelegationGroup, agentID string, args map[string]any, cwd, prompt string, mission bool) map[string]any {
	memberArgs := map[string]any{
		"agent_id":        agentID,
		"prompt":          prompt,
		"cwd":             cwd,
		"worktree_base":   group.BaseCommit,
		"sandbox":         strArg(args, "sandbox", ""),
		"permission_mode": strArg(args, "permission_mode", ""),
		"mode":            strArg(args, "mode", ""),
		"from_agent":      d.caller(args),
	}
	for _, key := range []string{"verify", "resume", "max_attempts", "until_done", "judge", "require_evidence", "hold_lease", "async", "from_session"} {
		if v, ok := args[key]; ok {
			memberArgs[key] = v
		}
	}
	if mission {
		if fb := d.missionFallback(group.Members, agentID, args["fallback"]); fb != nil {
			memberArgs["fallback"] = fb
		}
	} else if v, ok := args["fallback"]; ok {
		memberArgs["fallback"] = v
	}
	return memberArgs
}

func (d *Dispatcher) missionFallback(members []board.GroupMember, self string, explicit any) any {
	if s, ok := explicit.(string); ok && (s == "none" || s == "off") {
		return s
	}
	var out []string
	for _, m := range members {
		if m.Agent != self && !slices.Contains(out, m.Agent) {
			out = append(out, m.Agent)
		}
	}
	if extra, err := stringList(explicit); err == nil {
		for _, id := range extra {
			if id == "none" || id == "off" {
				return id
			}
			if id != self && !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	if cfg, err := loadJobsConfig(); err == nil {
		for _, id := range cfg.DefaultFallback {
			if id == self || slices.Contains(out, id) {
				continue
			}
			if _, _, berr := d.backendFor(id, emptyJob); berr == nil {
				out = append(out, id)
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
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
