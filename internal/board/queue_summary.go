package board

import (
	"fmt"
	"maps"
	"slices"
	"sort"
)

// HasQueuedWork 는 대기 중이거나 아직 완료 보고되지 않은 대기열 작업이 보드에 있는지 빠르게 확인한다.
func (b *Board) HasQueuedWork() bool {
	has := false
	_ = b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		for _, t := range st.Tasks {
			if t.Queue == nil {
				continue
			}
			if t.State == "submitted" || st.ReportedScopes[scopeKey(t.Queue.Scope)] == 0 {
				has = true
				return nil
			}
		}
		return nil
	})
	return has
}

func buildSchedulerSummary(st *boardState, now float64, dispatched int) (SchedulerState, []CompletedScopeReport) {
	sum := SchedulerState{EvaluatedAt: now, BlockedReasons: map[string]int{}}
	scopeMap := map[string]*ScopeSummary{}
	scopeTasks := map[string][]Task{}
	for _, t := range st.Tasks {
		if t.Queue == nil {
			continue
		}
		sk := scopeKey(t.Queue.Scope)
		sc := scopeMap[sk]
		if sc == nil {
			sc = &ScopeSummary{Scope: sk}
			scopeMap[sk] = sc
		}
		sc.Total++
		scopeTasks[sk] = append(scopeTasks[sk], t)
		countQueuedTask(t, &sum, sc)
	}
	if len(sum.BlockedReasons) == 0 {
		sum.BlockedReasons = nil
	}
	completed := finalizeScopes(st, scopeMap, scopeTasks, &sum, now)
	sum.Status, sum.Reason, sum.Detail = classifyScheduler(sum, dispatched)
	return sum, completed
}

func countQueuedTask(t Task, sum *SchedulerState, sc *ScopeSummary) {
	switch t.State {
	case "submitted":
		sum.Pending++
		sc.Pending++
		if t.Queue.BlockedReason != "" {
			sum.Blocked++
			sum.BlockedReasons[t.Queue.BlockedReason]++
		} else {
			sum.Ready++
		}
	case "working":
		sum.Running++
		sc.Working++
	case "completed":
		sum.Completed++
		sc.Completed++
	case "input-required":
		sum.Failed++
		sc.InputRequired++
	case "canceled":
		sum.Failed++
		sc.Canceled++
	default:
		sum.Failed++
		sc.Failed++
	}
}

func finalizeScopes(st *boardState, scopeMap map[string]*ScopeSummary, scopeTasks map[string][]Task, sum *SchedulerState, now float64) []CompletedScopeReport {
	keys := make([]string, 0, len(scopeMap))
	for k := range scopeMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var newlyDone []CompletedScopeReport
	for _, k := range keys {
		sc := scopeMap[k]
		sc.AllDone = sc.Total > 0 && sc.Pending == 0 && sc.Working == 0 && sc.InputRequired == 0
		if st.ReportedScopes != nil {
			sc.ReportedAt = st.ReportedScopes[k]
		}
		if sc.AllDone && sc.ReportedAt == 0 {
			if st.ReportedScopes == nil {
				st.ReportedScopes = map[string]float64{}
			}
			st.ReportedScopes[k] = now
			sc.ReportedAt = now
			recipient := "user"
			if tasks := scopeTasks[k]; len(tasks) > 0 && tasks[0].Creator != "" {
				recipient = tasks[0].Creator
			}
			newlyDone = append(newlyDone, CompletedScopeReport{
				Scope: k, Recipient: recipient, Summary: *sc, Tasks: scopeTasks[k],
			})
		}
		sum.Scopes = append(sum.Scopes, *sc)
	}
	return newlyDone
}

var blockedPriority = []string{
	ReasonPoolFull,
	ReasonQuotaLimited,
	ReasonPermissionDenied,
	ReasonNoCapableAgent,
	ReasonWaitingDependency,
	ReasonDependencyBlocked,
	ReasonAwaitingApproval,
}

func classifyScheduler(s SchedulerState, dispatched int) (string, string, string) {
	switch {
	case dispatched > 0:
		return ScheduleStatusActive, ReasonDispatched, fmt.Sprintf("%d건 즉시 배정됨", dispatched)
	case s.Running > 0:
		if s.Blocked > 0 {
			r := primaryBlockedReason(s.BlockedReasons)
			return ScheduleStatusActive, r, blockedDetailFor(r, s.Blocked)
		}
		return ScheduleStatusActive, ReasonDispatched, fmt.Sprintf("%d건 실행 중", s.Running)
	case s.Blocked > 0:
		r := primaryBlockedReason(s.BlockedReasons)
		return ScheduleStatusBlocked, r, blockedDetailFor(r, s.Blocked)
	case s.Completed+s.Failed > 0 && s.Pending == 0:
		return ScheduleStatusCompleted, ReasonAllCompleted, fmt.Sprintf("범위 작업 완료(완료 %d, 실패/보류 %d)", s.Completed, s.Failed)
	default:
		return ScheduleStatusIdle, ReasonNoWork, "실행 가능한 대기 작업 없음"
	}
}

func primaryBlockedReason(counts map[string]int) string {
	for _, r := range blockedPriority {
		if counts[r] > 0 {
			return r
		}
	}
	return ReasonNoWork
}

func blockedDetailFor(reason string, count int) string {
	labels := map[string]string{
		ReasonAwaitingApproval:  "사용자 승인 대기",
		ReasonWaitingDependency: "선행 작업 완료 대기",
		ReasonDependencyBlocked: "선행 작업 실패로 차단됨",
		ReasonPermissionDenied:  "실행 권한 부족",
		ReasonQuotaLimited:      "에이전트 사용량 한도/비가용",
		ReasonPoolFull:          "실행 슬롯/유휴 에이전트 부족",
		ReasonNoCapableAgent:    "조건에 맞는 실행 가능 에이전트 없음",
	}
	if label, ok := labels[reason]; ok {
		return fmt.Sprintf("%s (%d건)", label, count)
	}
	return fmt.Sprintf("배정 대기 (%d건)", count)
}

func schedulerChanged(prev *SchedulerState, next SchedulerState) bool {
	if prev == nil {
		return true
	}
	return prev.Status != next.Status || prev.Reason != next.Reason || prev.Detail != next.Detail ||
		prev.Pending != next.Pending || prev.Ready != next.Ready || prev.Running != next.Running ||
		prev.Blocked != next.Blocked || prev.Completed != next.Completed || prev.Failed != next.Failed ||
		!maps.Equal(prev.BlockedReasons, next.BlockedReasons) || !slices.Equal(prev.Scopes, next.Scopes)
}
