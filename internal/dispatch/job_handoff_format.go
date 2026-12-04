package dispatch

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

var (
	reIssueRef = regexp.MustCompile(`(?:#|이슈\s*#?)(\d+)`)
	rePRRef    = regexp.MustCompile(`https?://[^\s)]+/pull/\d+|(?i)PR\s*#\d+`)
)

func senderHandoffPrompt(rec board.HandoffRecord) string {
	return fmt.Sprintf("한도 임계값 도달로 작업을 인계한다(%s). 새 작업은 시작하지 말고 아래 항목만 짧게 답하라:\n"+
		"완료: <끝낸 일>\n남은 일: <남은 작업>\nPR: <PR URL 또는 없음>\n검증: <검증 결과>\n다음 명령: <다음 담당자가 실행할 명령>\n"+
		"EVIDENCE: <확인한 파일·커밋·명령 결과>\nUNVERIFIED: <확인하지 못한 항목>", rec.TriggerReason)
}

func mergeStructuredNote(rec *board.HandoffRecord, reply string) {
	if strings.TrimSpace(reply) == "" {
		return
	}
	if v := extractLabeledLine(reply, "완료 내용", "완료"); v != "" {
		rec.Completed = v
	}
	if v := extractLabeledLine(reply, "남은 일", "남은 작업"); v != "" {
		rec.Remaining = v
	}
	if v := extractLabeledLine(reply, "PR"); v != "" && v != "없음" {
		rec.PR = v
	}
	if v := extractLabeledLine(reply, "검증 결과", "검증"); v != "" {
		rec.VerifyResult = v
	}
	if v := extractLabeledLine(reply, "다음 명령"); v != "" {
		rec.NextCommand = v
	}
	ev, unv := extractEvidenceAndUnverified(reply)
	for _, e := range ev {
		rec.Evidence = appendUnique(rec.Evidence, e)
	}
	for _, u := range unv {
		rec.Unverified = appendUnique(rec.Unverified, u)
	}
}

func extractLabeledLine(text string, labels ...string) string {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-* "))
		for _, label := range labels {
			if strings.HasPrefix(trimmed, label+":") || strings.HasPrefix(trimmed, label+"：") {
				if val := strings.TrimSpace(trimmed[len(label)+1:]); val != "" {
					return val
				}
			}
		}
	}
	return ""
}

func extractEvidenceAndUnverified(text string) (ev, unv []string) {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-* "))
		upper := strings.ToUpper(trimmed)
		if strings.HasPrefix(upper, "EVIDENCE:") {
			if v := strings.TrimSpace(trimmed[len("EVIDENCE:"):]); v != "" {
				ev = appendUnique(ev, v)
			}
		} else if strings.HasPrefix(upper, "UNVERIFIED:") {
			if v := strings.TrimSpace(trimmed[len("UNVERIFIED:"):]); v != "" {
				unv = appendUnique(unv, v)
			}
		}
	}
	return ev, unv
}

func extractIssue(text string) string {
	if m := reIssueRef.FindStringSubmatch(text); len(m) == 2 {
		return "#" + m[1]
	}
	return ""
}

func extractPR(text string) string {
	return rePRRef.FindString(text)
}

func verifySummary(job board.TaskJob) string {
	if job.Verified {
		return "통과: " + job.Verify
	}
	if job.LastError != "" {
		return clip(job.LastError)
	}
	if job.Verify != "" {
		return "미실행/미통과: " + job.Verify
	}
	return "미지정"
}

func nextCommandFor(job board.TaskJob) string {
	if job.Verify != "" {
		return job.Verify
	}
	return "git status"
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func appendUnique(list []string, item string) []string {
	item = strings.TrimSpace(item)
	if item == "" || slices.Contains(list, item) {
		return list
	}
	return append(list, item)
}

func formatHandoffMarkdown(rec board.HandoffRecord) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# 작업 인계 기록 (%s)\n", rec.ID)
	fmt.Fprintf(&b, "- 작업 ID: %s\n- 발신: %s\n- 사유: %s (%s)\n", rec.TaskID, rec.FromAgent, rec.TriggerReason, rec.TriggerMetric)
	if rec.Issue != "" {
		fmt.Fprintf(&b, "- 작업 이슈: %s\n", rec.Issue)
	}
	if rec.Branch != "" || rec.Commit != "" {
		fmt.Fprintf(&b, "- 브랜치/커밋: %s @ %s\n", rec.Branch, rec.Commit)
	}
	if rec.CheckpointCommit != "" {
		fmt.Fprintf(&b, "- 체크포인트: %s (%s)\n", rec.CheckpointCommit, rec.CheckpointRef)
	}
	if rec.PR != "" {
		fmt.Fprintf(&b, "- PR: %s\n", rec.PR)
	}
	if rec.Completed != "" {
		fmt.Fprintf(&b, "- 완료 내용: %s\n", rec.Completed)
	}
	if rec.Remaining != "" {
		fmt.Fprintf(&b, "- 남은 일: %s\n", rec.Remaining)
	}
	if rec.VerifyResult != "" {
		fmt.Fprintf(&b, "- 검증 결과: %s\n", rec.VerifyResult)
	}
	if rec.NextCommand != "" {
		fmt.Fprintf(&b, "- 다음 명령: `%s`\n", rec.NextCommand)
	}
	if rec.WasCoordinator {
		fmt.Fprintf(&b, "- 지휘권 인계 대상: true (expected_term=%d, lease_handed_off=%t, confirmed=%s@%d)\n",
			rec.ExpectedTerm, rec.LeaseHandedOff, rec.ConfirmedLeader, rec.ConfirmedTerm)
	}
	if len(rec.Evidence) > 0 {
		fmt.Fprintf(&b, "EVIDENCE: %s\n", strings.Join(rec.Evidence, "; "))
	}
	if len(rec.Unverified) > 0 {
		fmt.Fprintf(&b, "UNVERIFIED: %s\n", strings.Join(rec.Unverified, "; "))
	}
	return b.String()
}

func handoffResumePrompt(original string, rec board.HandoffRecord) string {
	var b strings.Builder
	fmt.Fprintf(&b, "다른 에이전트(%s)가 한도 도달 전에 작업(%s)을 사전 인계했다.\n", rec.FromAgent, rec.TaskID)
	b.WriteString(formatHandoffMarkdown(rec))
	if rec.NoteFile != "" {
		fmt.Fprintf(&b, "- 핸드오프 파일: %s\n", rec.NoteFile)
	}
	if rec.LeaseError != "" {
		fmt.Fprintf(&b, "- 주의(지휘권 미승계): %s\n", rec.LeaseError)
	}
	b.WriteString("\n저장된 기록과 체크포인트(해당 시)를 확인해 이미 끝낸 부분은 반복하지 말고 남은 작업을 완료하라.\n\n원래 요청:\n\n")
	b.WriteString(original)
	return b.String()
}
