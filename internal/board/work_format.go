package board

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// FormatWorkRequestContent 는 request_work 의 구조화된 보드 메시지 본문을 만든다(#112).
func FormatWorkRequestContent(req WorkRequest, note string) string {
	b := &strings.Builder{}
	fmt.Fprintf(b, "에이전트: %s\n", req.FromAgent)
	if req.Session != "" {
		fmt.Fprintf(b, "세션: %s\n", req.Session)
	}
	fmt.Fprintf(b, "할 수 있는 일: %s\n", strings.Join(req.Capabilities, ", "))
	fmt.Fprintf(b, "남은 사용량: %s\n", req.RemainingQuota)
	fmt.Fprintf(b, "진행 중 작업 수: %d\n", req.ActiveTasks)
	if len(req.PendingItems) > 0 {
		fmt.Fprintf(b, "미완 항목: %s\n", strings.Join(req.PendingItems, "; "))
	} else {
		b.WriteString("미완 항목: 없음\n")
	}
	if note = strings.TrimSpace(note); note != "" {
		fmt.Fprintf(b, "메모: %s\n", note)
	}
	return strings.TrimSpace(b.String())
}

// ParseWorkRequestContent 는 직접 보낸 request_work 메시지 본문에서 필드를 추출한다.
func ParseWorkRequestContent(content string) WorkRequest {
	req := WorkRequest{ActiveTasks: -1}
	for _, rawLine := range strings.Split(content, "\n") {
		k, v, ok := splitColonLine(rawLine)
		if !ok {
			continue
		}
		switch {
		case matchesAnyKey(k, "세션", "session"):
			req.Session = v
		case matchesAnyKey(k, "할 수 있는 일", "가능 작업", "capabilities"):
			req.Capabilities = splitCommaList(v)
		case matchesAnyKey(k, "남은 사용량", "사용량", "quota", "remaining_quota"):
			req.RemainingQuota = v
		case matchesAnyKey(k, "진행 중 작업 수", "현재 작업 수", "active_tasks"):
			if fields := strings.Fields(v); len(fields) > 0 {
				if n, err := strconv.Atoi(fields[0]); err == nil && n >= 0 {
					req.ActiveTasks = n
				}
			}
		case matchesAnyKey(k, "미완 항목", "원래 일", "pending", "pending_items"):
			if !isNoneValue(v) {
				req.PendingItems = splitPendingList(v)
			}
		}
	}
	return req
}

func cleanStringList(items []string) []string {
	var out []string
	for _, it := range items {
		if s := strings.TrimSpace(it); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func mergeUniqueStrings(a, b []string) []string {
	out := slices.Clone(a)
	for _, s := range b {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
