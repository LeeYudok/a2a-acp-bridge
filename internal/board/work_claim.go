package board

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
)

var (
	// ErrWorkRequestNotFound 는 요청한 일 요청 ID 를 찾을 수 없을 때 반환한다.
	ErrWorkRequestNotFound = errors.New("일 요청을 찾을 수 없음")
	// ErrSelfClaimNotAllowed 는 미응답 상태가 아니거나 원래 작업 미완 항목이 남아 스스로 집을 수 없을 때 반환한다.
	ErrSelfClaimNotAllowed = errors.New("스스로 이슈를 집을 수 없는 상태")
)

// ClaimPolicy 는 지휘자가 팀원의 자율 이슈 집기(self-claim)에서 금지한 범위다(#112).
type ClaimPolicy struct {
	ForbiddenIssues []int    `json:"forbidden_issues,omitempty"`
	ForbiddenScopes []string `json:"forbidden_scopes,omitempty"`
	UpdatedBy       string   `json:"updated_by,omitempty"`
	UpdatedAt       float64  `json:"updated_at,omitempty"`
}

// OpenIssue 는 자율 집기 후보인 열린 이슈 요약이다(#112).
type OpenIssue struct {
	Number int      `json:"number"`
	Title  string   `json:"title"`
	Labels []string `json:"labels"`
	Body   string   `json:"body,omitempty"`
}

// SetClaimPolicy 는 자율 집기 금지 이슈·범위를 보드에 저장한다.
func (b *Board) SetClaimPolicy(policy ClaimPolicy) (ClaimPolicy, error) {
	policy.ForbiddenScopes = cleanStringList(policy.ForbiddenScopes)
	policy.UpdatedAt = nowSeconds()
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		cp := policy
		cp.ForbiddenIssues = slices.Clone(policy.ForbiddenIssues)
		st.ClaimPolicy = &cp
		return b.save(st)
	})
	return policy, err
}

// GetClaimPolicy 는 현재 자율 집기 금지 정책을 돌려준다.
func (b *Board) GetClaimPolicy() (ClaimPolicy, error) {
	var out ClaimPolicy
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		if st.ClaimPolicy != nil {
			out = *st.ClaimPolicy
			out.ForbiddenIssues = slices.Clone(st.ClaimPolicy.ForbiddenIssues)
			out.ForbiddenScopes = slices.Clone(st.ClaimPolicy.ForbiddenScopes)
		}
		return nil
	})
	return out, err
}

// ClaimWorkRequest 는 미응답(unanswered) 일 요청에 대해 팀원이 스스로 이슈를 잡았음을 기록하고 보드에 공지한다(#112).
// 원래 작업 미완 항목이 남아 있거나, 아직 지휘자 응답 대기 중(pending)이면 거절한다.
func (b *Board) ClaimWorkRequest(requestID, agentID, issueRef, announceTo, announceContent string) (WorkRequest, Message, error) {
	var outReq WorkRequest
	var outMsg Message
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		idx := findWorkRequestIndex(st.WorkRequests, requestID, agentID)
		if idx < 0 {
			return fmt.Errorf("%s: %w", requestID, ErrWorkRequestNotFound)
		}
		wr := &st.WorkRequests[idx]
		if wr.FromAgent != agentID {
			return fmt.Errorf("요청자 %s 가 아니라 %s 는 집을 수 없음: %w", wr.FromAgent, agentID, ErrSelfClaimNotAllowed)
		}
		if wr.HasPendingOriginal || len(wr.PendingItems) > 0 {
			return fmt.Errorf("원래 작업 미완 항목(%s)을 먼저 끝내야 함: %w", strings.Join(wr.PendingItems, ", "), ErrSelfClaimNotAllowed)
		}
		if wr.Status != WorkRequestUnanswered {
			return fmt.Errorf("현재 상태 %s 는 지휘자 미응답(unanswered) 상태가 아님: %w", wr.Status, ErrSelfClaimNotAllowed)
		}
		wr.Status = WorkRequestSelfClaimed
		wr.Resolution = "self_claimed"
		wr.ClaimedIssue = issueRef
		wr.AnsweredAt = nowSeconds()
		target := announceTo
		if target == "" {
			target = wr.ToAgent
		}
		msg, err := addMessage(&st, agentID, target, announceContent, "sync", wr.TaskID, "", wr.Session)
		if err != nil {
			return err
		}
		if err := b.save(st); err != nil {
			return err
		}
		outReq, outMsg = *wr, msg
		return nil
	})
	return outReq, outMsg, err
}

func findWorkRequestIndex(list []WorkRequest, requestID, agentID string) int {
	for i := len(list) - 1; i >= 0; i-- {
		if requestID != "" {
			if list[i].RequestID == requestID {
				return i
			}
			continue
		}
		if list[i].FromAgent == agentID && list[i].Status == WorkRequestUnanswered {
			return i
		}
	}
	return -1
}

// SelectSelfClaimIssue 는 담당자(owner:*) 없고 우선순위 라벨이 있으며 금지 범위에 걸리지 않는 최우선 이슈를 고른다(#112).
func SelectSelfClaimIssue(candidates []OpenIssue, policy ClaimPolicy) (OpenIssue, string, bool) {
	type scored struct {
		issue OpenIssue
		label string
		rank  int
	}
	var eligible []scored
	for _, issue := range candidates {
		if hasOwnerLabel(issue.Labels) || slices.Contains(policy.ForbiddenIssues, issue.Number) {
			continue
		}
		if matchesForbiddenScope(issue, policy.ForbiddenScopes) {
			continue
		}
		rank, label, ok := issuePriorityRank(issue.Labels)
		if !ok {
			continue
		}
		eligible = append(eligible, scored{issue: issue, label: label, rank: rank})
	}
	if len(eligible) == 0 {
		return OpenIssue{}, "", false
	}
	sort.Slice(eligible, func(i, j int) bool {
		if eligible[i].rank != eligible[j].rank {
			return eligible[i].rank < eligible[j].rank
		}
		return eligible[i].issue.Number < eligible[j].issue.Number
	})
	return eligible[0].issue, eligible[0].label, true
}

func hasOwnerLabel(labels []string) bool {
	for _, l := range labels {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(l)), "owner:") {
			return true
		}
	}
	return false
}

func matchesForbiddenScope(issue OpenIssue, scopes []string) bool {
	if len(scopes) == 0 {
		return false
	}
	haystack := strings.ToLower(issue.Title + "\n" + issue.Body + "\n" + strings.Join(issue.Labels, " "))
	for _, scope := range scopes {
		if s := strings.ToLower(strings.TrimSpace(scope)); s != "" && strings.Contains(haystack, s) {
			return true
		}
	}
	return false
}

func issuePriorityRank(labels []string) (int, string, bool) {
	bestRank, bestLabel := 999, ""
	for _, raw := range labels {
		l := strings.ToLower(strings.TrimSpace(raw))
		r := priorityRankForLabel(l)
		if r >= 0 && r < bestRank {
			bestRank, bestLabel = r, raw
		}
	}
	return bestRank, bestLabel, bestRank < 999
}

func priorityRankForLabel(l string) int {
	switch l {
	case "p0", "priority:p0", "priority:critical", "priority:urgent", "우선순위:긴급", "우선순위:최상":
		return 0
	case "p1", "priority:p1", "priority:high", "우선순위:높음", "우선순위:상":
		return 1
	case "p2", "priority:p2", "priority:medium", "우선순위:보통", "우선순위:중":
		return 2
	case "p3", "priority:p3", "priority:low", "우선순위:낮음", "우선순위:하":
		return 3
	default:
		if strings.HasPrefix(l, "priority:") || strings.HasPrefix(l, "우선순위:") {
			return 4
		}
		return -1
	}
}

// DetectPendingOriginalItems 는 해당 에이전트의 원래 작업에 남은 미완 항목(input-required·failed 작업, 미읽음 리뷰 지적·UNVERIFIED)을 찾는다(#112).
func DetectPendingOriginalItems(tasks []Task, messages []Message, agentID string) []string {
	var items []string
	for _, t := range tasks {
		if t.Assignee != agentID {
			continue
		}
		if t.State == "input-required" || t.State == "failed" {
			items = append(items, fmt.Sprintf("task %s (%s)", t.TaskID, t.State))
		}
	}
	for _, m := range messages {
		if m.ToAgent != agentID || m.ReadAt > 0 || m.Intent != "review" {
			continue
		}
		if hasReviewPendingMarker(m.Content) {
			items = append(items, fmt.Sprintf("review %s (task %s)", m.MessageID, m.TaskID))
		}
	}
	return cleanStringList(items)
}

func hasReviewPendingMarker(content string) bool {
	lower := strings.ToLower(content)
	if strings.Contains(lower, "verdict: issue") || strings.Contains(content, "지적") {
		return true
	}
	for _, line := range strings.Split(content, "\n") {
		k, v, ok := splitColonLine(line)
		if ok && matchesAnyKey(k, "unverified", "미확인") && !isNoneValue(v) {
			return true
		}
	}
	return false
}
