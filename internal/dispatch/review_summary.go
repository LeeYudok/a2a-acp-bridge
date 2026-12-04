package dispatch

import (
	"fmt"
	"strings"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

const (
	stanceApprove = "approve"
	stanceConcern = "concern"
	stanceError   = "error"
	stanceUnknown = "unknown"
)

// ReviewOutcome 은 리뷰 그룹의 개별 작업자 결과 요약이다(#97).
type ReviewOutcome struct {
	Agent    string `json:"agent"`
	TaskID   string `json:"task_id,omitempty"`
	State    string `json:"state"`
	Stance   string `json:"stance"`
	Evidence string `json:"evidence,omitempty"`
	Summary  string `json:"summary,omitempty"`
	Error    string `json:"error,omitempty"`
}

// ReviewGroupSummary 는 리뷰 그룹의 정족수·결과 비교·불일치 에스컬레이션 요약이다(#97).
type ReviewGroupSummary struct {
	GroupID    string          `json:"group_id"`
	BaseCommit string          `json:"base_commit,omitempty"`
	Quorum     int             `json:"quorum"`
	Succeeded  int             `json:"succeeded"`
	Failed     int             `json:"failed"`
	Pending    int             `json:"pending"`
	QuorumMet  bool            `json:"quorum_met"`
	Diverged   bool            `json:"diverged,omitempty"`
	Escalation string          `json:"escalation,omitempty"`
	Outcomes   []ReviewOutcome `json:"outcomes"`
}

func summarizeReviewGroup(group board.DelegationGroup, tasks []board.Task) ReviewGroupSummary {
	taskByID := make(map[string]board.Task, len(tasks))
	for _, task := range tasks {
		taskByID[task.TaskID] = task
	}
	quorum := group.Quorum
	if quorum <= 0 {
		quorum = min(defaultReviewQuorum, len(group.Members))
	}
	summary := ReviewGroupSummary{
		GroupID:    group.ID,
		BaseCommit: group.BaseCommit,
		Quorum:     quorum,
		Outcomes:   make([]ReviewOutcome, 0, len(group.Members)),
	}
	var approves, concerns int
	for _, member := range group.Members {
		outcome := buildReviewOutcome(member, taskByID[member.TaskID])
		summary.Outcomes = append(summary.Outcomes, outcome)
		switch {
		case !member.Done:
			summary.Pending++
		case outcome.Error != "" || outcome.State == "failed" || outcome.State == "canceled":
			summary.Failed++
		default:
			summary.Succeeded++
			if outcome.Stance == stanceApprove {
				approves++
			} else if outcome.Stance == stanceConcern {
				concerns++
			}
		}
	}
	summary.QuorumMet = summary.Succeeded >= summary.Quorum
	if approves > 0 && concerns > 0 {
		summary.Diverged = true
		summary.Escalation = buildDivergenceEscalation(summary.Outcomes)
	}
	return summary
}

func buildReviewOutcome(member board.GroupMember, task board.Task) ReviewOutcome {
	out := ReviewOutcome{
		Agent:  member.Agent,
		TaskID: member.TaskID,
		State:  task.State,
		Stance: stanceUnknown,
		Error:  member.Error,
	}
	if out.State == "" {
		if member.Error != "" {
			out.State = "failed"
		} else if member.Done {
			out.State = "completed"
		} else {
			out.State = "working"
		}
	}
	if out.Error != "" || out.State == "failed" || out.State == "canceled" {
		out.Stance = stanceError
		return out
	}
	reply := lastReplyContent(task)
	out.Stance = classifyReviewStance(reply)
	out.Evidence = extractEvidenceBlock(reply)
	out.Summary = clip(strings.TrimSpace(reply))
	return out
}

func lastReplyContent(task board.Task) string {
	for i := len(task.Messages) - 1; i >= 0; i-- {
		if task.Messages[i].Intent == "reply" || task.Messages[i].Intent == "review" {
			return task.Messages[i].Content
		}
	}
	return ""
}

func classifyReviewStance(reply string) string {
	trimmed := strings.TrimSpace(reply)
	if trimmed == "" {
		return stanceUnknown
	}
	if verdict, _, ok := parseVerdict(trimmed); ok {
		if verdict == verdictDone {
			return stanceApprove
		}
		return stanceConcern
	}
	lower := strings.ToLower(trimmed)
	for _, kw := range []string{
		"request_changes", "changes_requested", "changes requested", "reject", "do not merge",
		"not lgtm", "lgtm 아님", "수정 필요", "반려", "지적", "결함", "버그", "실패", "불합격", "문제 있음", "보완 필요",
	} {
		if strings.Contains(lower, kw) {
			return stanceConcern
		}
	}
	for _, kw := range []string{"lgtm", "approved", "approve", "승인", "이상 없음", "문제 없음", "통과"} {
		if strings.Contains(lower, kw) {
			return stanceApprove
		}
	}
	return stanceUnknown
}

func extractEvidenceBlock(reply string) string {
	var lines []string
	for _, raw := range strings.Split(reply, "\n") {
		s := strings.Trim(strings.TrimSpace(raw), "`*_ ")
		if val, ok := strings.CutPrefix(s, "EVIDENCE:"); ok && strings.TrimSpace(val) != "" {
			lines = append(lines, strings.TrimSpace(val))
		}
	}
	return clip(strings.Join(lines, " | "))
}

func buildDivergenceEscalation(outcomes []ReviewOutcome) string {
	var b strings.Builder
	b.WriteString("리뷰 결과 불일치 에스컬레이션(#97): 작업자 간 판정이 엇갈려 위임자 확인이 필요합니다.")
	for _, o := range outcomes {
		ev := o.Evidence
		if ev == "" {
			ev = "(EVIDENCE 없음)"
		}
		fmt.Fprintf(&b, "\n- %s(%s, %s): EVIDENCE: %s", o.Agent, o.TaskID, o.Stance, ev)
	}
	return b.String()
}

func groupQuorumWarning(result GroupResult) string {
	if result.QuorumMet {
		return ""
	}
	slotHint := ""
	if result.FreeSlots != nil {
		slotHint = " " + result.FreeSlots.FormatSummary() + "."
	}
	return fmt.Sprintf("그룹 quorum 미달: 필요=%d, 성공=%d, 실패=%d, 대기=%d.%s 리뷰 판정은 quorum 을 채운 뒤 사용하라",
		result.Quorum, result.Succeeded, result.Failed, result.Pending, slotHint)
}
