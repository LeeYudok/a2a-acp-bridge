package dispatch

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// ParallelSplitReport 는 단일 위임 프롬프트의 독립 항목 분해 검사 결과다(#97).
type ParallelSplitReport struct {
	Items   []string `json:"items,omitempty"`
	Reasons []string `json:"reasons,omitempty"`
	Warning string   `json:"warning,omitempty"`
}

const parallelSplitArtifactName = "parallel_split"

var (
	checklistLineRe = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+\[[ xX]\]\s+(.+)$`)
	listItemLineRe  = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+(.+)$`)
	hashIssueRe     = regexp.MustCompile(`(?:^|[^0-9A-Za-z_])#([1-9][0-9]{0,5})(?:[^0-9A-Za-z_]|$)`)
	wordIssueRe     = regexp.MustCompile(`(?i)(?:이슈|issue)\s+#?([1-9][0-9]{0,5})(?:[^0-9A-Za-z_]|$)`)
)

// parallelSplitCheck 는 단일 위임 프롬프트에 독립 항목이 여러 개 들어왔는지 검사한다(#97).
// warn(기본)은 경고를 남기고 통과, enforce 는 거절, off 는 건너뛴다.
func parallelSplitCheck(mode, prompt string, slots *SlotSummary) (ParallelSplitReport, error) {
	var rep ParallelSplitReport
	if mode == contractOff {
		return rep, nil
	}
	items, reasons := detectIndependentTasks(prompt)
	if len(reasons) == 0 {
		return rep, nil
	}
	rep.Items, rep.Reasons = items, reasons
	slotHint := ""
	if slots != nil {
		slotHint = " " + slots.FormatSummary() + "."
	}
	if mode == contractEnforce {
		return rep, fmt.Errorf("독립 작업 단일 위임 차단(parallel_split=enforce): 한 프롬프트에 독립 항목이 여러 개 감지되었습니다(%s). `a2a_delegate_group` 또는 작업별 병렬 위임으로 분해하라.%s",
			strings.Join(reasons, ", "), slotHint)
	}
	rep.Warning = fmt.Sprintf("독립 작업 단일 위임 경고: 한 프롬프트에 독립 항목이 여러 개 감지되었습니다(%s). `a2a_delegate_group` 또는 작업별 병렬 위임을 권장합니다.%s",
		strings.Join(reasons, ", "), slotHint)
	return rep, nil
}

// detectIndependentTasks 는 체크리스트 2개 이상, 서로 다른 이슈 번호 2개 이상,
// 독립 목록 항목 3개 이상을 찾아 근거와 항목을 돌려준다(#97).
func detectIndependentTasks(prompt string) ([]string, []string) {
	lines := extractTaskBodyLines(prompt)
	var checklists, listItems []string
	for _, line := range lines {
		if m := checklistLineRe.FindStringSubmatch(line); m != nil {
			checklists = append(checklists, strings.TrimSpace(m[1]))
			continue
		}
		if _, isHeader := contractHeaderItem(line); isHeader {
			continue
		}
		if m := listItemLineRe.FindStringSubmatch(line); m != nil {
			listItems = append(listItems, strings.TrimSpace(m[1]))
		}
	}
	issues := collectDistinctIssues(lines)
	var items, reasons []string
	if len(checklists) >= 2 {
		reasons = append(reasons, fmt.Sprintf("체크리스트 %d건", len(checklists)))
		items = append(items, checklists...)
	}
	if len(issues) >= 2 {
		reasons = append(reasons, fmt.Sprintf("서로 다른 이슈 번호 %d건(%s)", len(issues), strings.Join(issues, ", ")))
		items = append(items, issues...)
	}
	if len(listItems) >= 3 {
		reasons = append(reasons, fmt.Sprintf("독립 목록 항목 %d건", len(listItems)))
		items = append(items, listItems...)
	}
	return items, reasons
}

// extractTaskBodyLines 는 코드 펜스와 메타데이터 섹션(근거 자료·금지 구역·검증·보고 형식 등)을 뺀 본문 줄만 모은다.
func extractTaskBodyLines(prompt string) []string {
	var out []string
	inFence, inMeta := false, false
	for _, raw := range strings.Split(prompt, "\n") {
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence || trimmed == "" {
			continue
		}
		skipLine, nextMeta := classifySectionLine(trimmed, inMeta)
		inMeta = nextMeta
		if skipLine || inMeta {
			continue
		}
		out = append(out, raw)
	}
	return out
}

func classifySectionLine(trimmed string, currentMeta bool) (skipLine, nextMeta bool) {
	isHeading := strings.HasPrefix(trimmed, "#")
	item, ok := contractHeaderItem(trimmed)
	if ok {
		meta := isMetadataContractKey(item.key)
		if isHeading || hasNoInlineValue(trimmed) {
			return true, meta
		}
		return meta, false
	}
	if isHeading {
		return true, false
	}
	return false, currentMeta
}

func isMetadataContractKey(key string) bool {
	switch key {
	case "sources", "forbidden", "verification", "report", "review_target", "perspective":
		return true
	default:
		return false
	}
}

func hasNoInlineValue(trimmed string) bool {
	idx := strings.Index(trimmed, ":")
	return idx < 0 || strings.TrimSpace(trimmed[idx+1:]) == ""
}

func collectDistinctIssues(lines []string) []string {
	var issues []string
	for _, line := range lines {
		if isReferenceLine(line) {
			continue
		}
		for _, re := range []*regexp.Regexp{hashIssueRe, wordIssueRe} {
			for _, m := range re.FindAllStringSubmatch(line, -1) {
				tag := "#" + m[1]
				if !slices.Contains(issues, tag) {
					issues = append(issues, tag)
				}
			}
		}
	}
	return issues
}

func isReferenceLine(line string) bool {
	lower := strings.ToLower(strings.TrimSpace(line))
	for _, prefix := range []string{"관련:", "참고:", "ref:", "related:", "see:"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}
