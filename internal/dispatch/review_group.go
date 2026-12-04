package dispatch

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

func reviewQuorumFor(args map[string]any, cfg jobsConfig) (int, bool, error) {
	if v, ok := args["review_quorum"]; ok && v != nil {
		n, err := poolInt(v, "review_quorum")
		if err != nil {
			return 0, false, err
		}
		if n < 1 || n > 16 {
			return 0, false, fmt.Errorf("review_quorum 은 1~16 이어야 합니다: %d", n)
		}
		return n, true, nil
	}
	return cfg.reviewQuorum(), cfg.ReviewQuorum != nil, nil
}

// selectReviewPeers 는 리뷰 기본 그룹에 참여할 서로 다른 작업자를 quorum 명까지 고른다(#97).
func (d *Dispatcher) selectReviewPeers(primary, from string, spec board.TaskJob, cfg jobsConfig, quorum int, explicitQuorum bool) ([]string, bool) {
	pool := cfg.reviewCandidates()
	configured := len(pool) > 0 || explicitQuorum
	if len(pool) == 0 && explicitQuorum {
		for _, c := range agents.Cards() {
			pool = append(pool, c.ID)
		}
	}
	if !configured {
		return []string{primary}, false
	}
	view := spec
	view.ReadOnly, view.Mode, view.Model, view.Sandbox, view.PermissionMode = true, "", "", "", ""
	slots := d.slotSummary()
	selected := []string{primary}
	for _, id := range pool {
		if len(selected) >= quorum {
			break
		}
		if id == from || slices.Contains(selected, id) || d.Board.CooldownUntil(id) > 0 {
			continue
		}
		card, ok := agents.Find(id)
		if !ok || !card.Executable || card.Availability == "unavailable" || card.Availability == "offline" {
			continue
		}
		if _, _, err := d.backendFor(id, view); err != nil {
			continue
		}
		if !familyHasSlot(slots, card) {
			continue
		}
		selected = append(selected, id)
	}
	return selected, true
}

func familyHasSlot(slots *SlotSummary, card agents.Card) bool {
	if slots == nil {
		return true
	}
	if slots.FreeSlots != nil && *slots.FreeSlots <= 0 {
		return false
	}
	family := card.Family
	if family == "" {
		family = card.ID
	}
	for _, f := range slots.Families {
		if f.Family == family && f.FreeSlots != nil && *f.FreeSlots <= 0 {
			return false
		}
	}
	return true
}

// maybeAutoReviewGroup 은 읽기 전용 리뷰 단일 위임을 review_quorum(기본 2) 그룹으로 자동 확장한다(#97).
func (d *Dispatcher) maybeAutoReviewGroup(
	ctx context.Context, args map[string]any, agentID string, spec board.TaskJob,
	t agyTurn, cfg jobsConfig, contract PromptContractReport, splitRep ParallelSplitReport,
) (AgyDelegateResult, bool, string, error) {
	if !spec.ReadOnly || t.sid != "" || t.sessionName != "" || boolArg(args, "async", false) {
		return AgyDelegateResult{}, false, "", nil
	}
	quorum, explicitQuorum, err := reviewQuorumFor(args, cfg)
	if err != nil {
		return AgyDelegateResult{}, false, "", err
	}
	if quorum < 2 {
		return AgyDelegateResult{}, false, "", nil
	}
	reviewers, configured := d.selectReviewPeers(agentID, t.from, spec, cfg, quorum, explicitQuorum)
	if !configured {
		return AgyDelegateResult{}, false, "", nil
	}
	if len(reviewers) < 2 {
		return AgyDelegateResult{}, false, shortfallWarning(quorum, agentID, d.slotSummary()), nil
	}
	res, err := d.runAutoReviewGroup(ctx, reviewers, quorum, args, t, contract, splitRep)
	return res, true, "", err
}

func shortfallWarning(quorum int, agentID string, slots *SlotSummary) string {
	hint := ""
	if slots != nil {
		hint = " " + slots.FormatSummary() + "."
	}
	return fmt.Sprintf("리뷰 quorum(%d) 미달: 가용한 추가 리뷰어가 없어 %s 단독으로 실행했습니다.%s 리뷰는 2명 이상 병렬 그룹이 기본입니다", quorum, agentID, hint)
}

func (d *Dispatcher) runAutoReviewGroup(
	ctx context.Context, reviewers []string, quorum int, args map[string]any,
	t agyTurn, contract PromptContractReport, splitRep ParallelSplitReport,
) (AgyDelegateResult, error) {
	explicitBase := strArg(args, "worktree_base", "")
	base := explicitBase
	if base == "" {
		base = "HEAD"
	}
	commit, gitErr := gitWorktree(ctx, t.cwd, "rev-parse", "--verify", "--end-of-options", base+"^{commit}")
	if gitErr != nil && explicitBase != "" {
		return AgyDelegateResult{}, gitErr
	}
	group, err := d.Board.CreateGroup(commit, reviewers, quorum)
	if err != nil {
		return AgyDelegateResult{}, err
	}
	groupArgs := maps.Clone(args)
	if groupArgs == nil {
		groupArgs = map[string]any{}
	}
	groupArgs["sandbox"] = "read-only"
	groupArgs["permission_mode"] = "plan"
	groupArgs["mode"] = "plan"
	groupRes, primaryRes, runErr := d.runGroupMembers(ctx, group, groupArgs, t.cwd, t.prompt, commit != "")
	summary := summarizeReviewGroup(groupRes.Group, groupRes.Tasks)
	out := extractPrimaryResult(reviewers[0], primaryRes, groupRes)
	out.GroupID = group.ID
	out.ReviewGroup = &summary
	out.BoardWarning = joinWarnings(out.BoardWarning, contract.Warning)
	out.BoardWarning = joinWarnings(out.BoardWarning, splitRep.Warning)
	out.BoardWarning = joinWarnings(out.BoardWarning, groupRes.Warning)
	if summary.Diverged && summary.Escalation != "" {
		out.Response = strings.TrimSpace(out.Response + "\n\n" + summary.Escalation)
	}
	return out, runErr
}

func extractPrimaryResult(agentID string, raw any, groupRes GroupResult) AgyDelegateResult {
	switch r := raw.(type) {
	case AgyDelegateResult:
		return r
	case CodexDelegateResult:
		return AgyDelegateResult{
			Agent: r.Agent, Protocol: r.Protocol, SessionID: r.ThreadID, SessionName: r.SessionName,
			TaskID: r.TaskID, Response: r.Response, BoardWarning: r.BoardWarning, ToolCalls: []string{},
			extra: jobTurn{AllMessages: r.AllMessages},
		}
	case ClaudeDelegateResult:
		return AgyDelegateResult{
			Agent: r.Agent, Protocol: r.Protocol, SessionID: r.SessionID, SessionName: r.SessionName,
			TaskID: r.TaskID, Response: r.Response, StopReason: r.StopReason, BoardWarning: r.BoardWarning,
			ToolCalls: []string{}, extra: jobTurn{CostUSD: r.CostUSD},
		}
	case PiDelegateResult:
		return AgyDelegateResult{
			Agent: r.Agent, Protocol: r.Protocol, SessionID: r.SessionID, SessionName: r.SessionName,
			TaskID: r.TaskID, Response: r.Response, StopReason: r.StopReason, BoardWarning: r.BoardWarning,
			ToolCalls: []string{}, recovered: r.Recovered, extra: jobTurn{CostUSD: r.CostUSD, Model: r.Model},
		}
	case CommandDelegateResult:
		return AgyDelegateResult{
			Agent: r.Agent, Protocol: r.Protocol, TaskID: r.TaskID, Response: r.Response,
			BoardWarning: r.BoardWarning, ToolCalls: []string{},
		}
	}
	taskID := ""
	if len(groupRes.Group.Members) > 0 {
		taskID = groupRes.Group.Members[0].TaskID
	}
	return AgyDelegateResult{Agent: agentID, TaskID: taskID, ToolCalls: []string{}}
}
