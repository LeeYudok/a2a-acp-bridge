package board

import (
	"fmt"
	"regexp"
	"strings"
)

var reZeroPercent = regexp.MustCompile(`(?:^|[^0-9])0(?:\.0+)?%`)

func resolveRollcallOnReply(st *boardState, msg Message) {
	for i := len(st.Rollcalls) - 1; i >= 0; i-- {
		rc := &st.Rollcalls[i]
		for j := range rc.Targets {
			t := &rc.Targets[j]
			matched := (msg.ReplyTo != "" && msg.ReplyTo == t.MessageID) ||
				(msg.TaskID != "" && msg.TaskID == t.TaskID && msg.FromAgent == t.Agent && msg.ToAgent == rc.Initiator)
			if !matched {
				continue
			}
			applyRollcallReply(t, msg, st.Tasks)
			return
		}
	}
}

func applyRollcallReply(t *RollcallTarget, msg Message, tasks []Task) {
	t.Status = RollcallResponded
	t.RespondedAt = msg.CreatedAt
	t.ReplyMessageID = msg.MessageID
	t.Evidence = msg.Evidence
	parseRollcallReplyFields(t, msg.Content)
	if liveState, liveTask, livePhase, liveUpdated := snapshotTargetBoardState(tasks, RollcallTargetSpec{
		Agent: t.Agent, Session: t.Session, TaskID: t.BoardTaskID,
	}); liveState != "" {
		t.BoardState, t.BoardTaskID, t.BoardPhase, t.BoardUpdatedAt = liveState, liveTask, livePhase, liveUpdated
	}
	ReconcileRollcallTarget(t)
}

// ReconcileRollcallTarget 은 점호 응답과 보드 상태·카드 가용성을 대조해 어긋남과 권장 조치를 계산한다(#112).
func ReconcileRollcallTarget(t *RollcallTarget) {
	t.Mismatch, t.MismatchReason = false, ""
	boardWorking := t.BoardState == "working"
	switch t.ReportedState {
	case "blocked":
		if boardWorking {
			t.Mismatch = true
			t.MismatchReason = "board=working, reported=blocked"
		}
		t.RecommendedAction = "coordinator_unblock"
	case "idle":
		if boardWorking {
			t.Mismatch = true
			t.MismatchReason = "board=working, reported=idle"
		}
		t.RecommendedAction = idleRecommendedAction(t)
	case "working":
		if !boardWorking {
			t.Mismatch = true
			t.MismatchReason = fmt.Sprintf("board=%s, reported=working", t.BoardState)
			t.RecommendedAction = "sync_board"
		} else {
			t.RecommendedAction = "continue"
		}
	default:
		t.RecommendedAction = "review_response"
	}
	t.AvailabilityDrift = (t.CardAvailability == "limited" || t.CardAvailability == "unavailable") &&
		(t.ReportedState == "working" || t.ReportedState == "idle")
}

func idleRecommendedAction(t *RollcallTarget) string {
	if len(t.PendingItems) > 0 {
		return "finish_original_work"
	}
	q := strings.ToLower(t.RemainingQuota)
	if reZeroPercent.MatchString(q) || strings.Contains(q, "exhausted") || strings.Contains(q, "소진") || strings.Contains(q, "한도 초과") || strings.Contains(q, "한도 도달") {
		return "quota_limited"
	}
	return "assign_work"
}

func parseRollcallReplyFields(t *RollcallTarget, content string) {
	for _, rawLine := range strings.Split(content, "\n") {
		k, v, ok := splitColonLine(rawLine)
		if !ok {
			continue
		}
		switch {
		case matchesAnyKey(k, "상태", "놀고 있는지", "state", "status"):
			t.ReportedState = normalizeReportedState(v)
		case matchesAnyKey(k, "지금 하는 일", "현재 작업", "결과 지점", "current_work", "work"):
			t.CurrentWork = v
		case matchesAnyKey(k, "막힌 것", "막힌 이유", "blocker"):
			if !isNoneValue(v) {
				t.Blocker = v
			}
		case matchesAnyKey(k, "남은 사용량", "사용량", "quota", "remaining_quota"):
			t.RemainingQuota = v
		case matchesAnyKey(k, "미완 항목", "원래 일", "pending", "pending_items"):
			if !isNoneValue(v) {
				t.PendingItems = splitPendingList(v)
			}
		}
	}
	if t.ReportedState == "" {
		t.ReportedState = inferReportedState(t.Blocker, content)
	}
}

func normalizeReportedState(v string) string {
	lower := strings.ToLower(strings.TrimSpace(v))
	switch {
	case strings.Contains(lower, "blocked") || strings.Contains(lower, "막힘") || strings.Contains(lower, "차단"):
		return "blocked"
	case strings.Contains(lower, "idle") || strings.Contains(lower, "놀고") || strings.Contains(lower, "대기") || strings.Contains(lower, "유휴") || lower == "yes" || lower == "예":
		return "idle"
	case strings.Contains(lower, "working") || strings.Contains(lower, "작업 중") || strings.Contains(lower, "진행") || lower == "no" || lower == "아니오":
		return "working"
	default:
		return ""
	}
}

func inferReportedState(blocker, content string) string {
	if blocker != "" {
		return "blocked"
	}
	return normalizeReportedState(content)
}

func splitColonLine(line string) (string, string, bool) {
	s := strings.TrimSpace(line)
	s = strings.TrimLeft(s, "-*•# ")
	idx := strings.IndexAny(s, ":：")
	if idx <= 0 {
		return "", "", false
	}
	key := strings.ToLower(strings.TrimSpace(strings.Trim(s[:idx], "*_` ")))
	val := strings.TrimSpace(s[idx+1:])
	return key, val, key != "" && val != ""
}

func matchesAnyKey(key string, names ...string) bool {
	for _, n := range names {
		if key == n {
			return true
		}
	}
	return false
}

func splitCommaList(v string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == '·' || r == '/' }) {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return cleanStringList(out)
}

func splitPendingList(v string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(v, func(r rune) bool { return r == ';' || r == ',' }) {
		if s := strings.TrimSpace(part); s != "" && !isNoneValue(s) {
			out = append(out, s)
		}
	}
	return cleanStringList(out)
}

func isNoneValue(v string) bool {
	lower := strings.ToLower(strings.TrimSpace(v))
	return lower == "" || lower == "없음" || lower == "none" || lower == "n/a" || lower == "-"
}
