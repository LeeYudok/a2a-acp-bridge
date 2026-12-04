package dispatch

import (
	"fmt"
	"slices"
	"strings"
)

// PromptContractReport 는 프롬프트 계약 검사 결과(#98)다. 위임 기록과 응답 경고에 남는다.
type PromptContractReport struct {
	Missing []string `json:"missing,omitempty"` // 빠진 필수 항목(대표 표기)
	Warning string   `json:"warning,omitempty"` // warn 등급의 응답 Warning 문구
}

// 위임 프롬프트 계약(#98). 서로 주고받는 프롬프트 품질이 결과 품질을 좌우하므로
// 목표·근거 자료·범위·금지 구역·검증·보고 형식을 필수로 본다. 항목은 `## 목표` 같은
// 마크다운 제목이나 `목표:` 같은 줄로 알아본다. 리뷰 위임엔 대상 커밋 SHA 와 관점도 본다.
//
// jobs.json 의 prompt_contract 로 등급을 고른다:
//   - enforce(기본): 빠진 항목이 있으면 위임을 거절하고 빠진 항목을 오류에 알려 준다
//   - warn: 위임은 통과시키되 빠진 항목을 응답 Warning 과 작업 기록에 남긴다
//   - off: 검사하지 않는다

// 계약 검사 등급
const (
	contractEnforce = "enforce"
	contractWarn    = "warn"
	contractOff     = "off"
)

// contractItem 는 계약 항목 하나(논리 이름·표기·요구 설명)다.
type contractItem struct {
	key     string   // 논리 이름
	para    string   // 대표 표기(기록·오류에 쓴다)
	aliases []string // 그 밖에 인정하는 줄머리 표기
	desc    string   // 빠졌을 때 오류에 넣을 요구 문구
	review  bool     // true 면 리뷰 위임에서만 필수
}

// contractItems 는 모든 위임 프롬프트의 필수 항목이다.
var contractItems = []contractItem{
	{key: "goal", para: "목표", aliases: []string{"완료 조건", "완료 기준", "goal"},
		desc: "무엇이 끝나면 완료인지 쓴다"},
	{key: "sources", para: "근거 자료", aliases: []string{"근거자료", "근거", "참고 자료", "참고자료", "읽을 자료"},
		desc: "읽을 파일·이슈·커밋·PR 경로와 번호를 쓴다"},
	{key: "scope", para: "범위", aliases: []string{"고칠 곳", "작업 범위", "scope"},
		desc: "고칠 파일·디렉터리를 쓴다"},
	{key: "forbidden", para: "금지 구역", aliases: []string{"금지구역", "건드리지 말", "건드리면 안 되는"},
		desc: "건드리지 말아야 할 파일·디렉터리를 쓴다"},
	{key: "verification", para: "검증", aliases: []string{"검증 방법", "검증 명령"},
		desc: "실행할 검증 명령 또는 verify 인자를 쓴다"},
	{key: "report", para: "보고 형식", aliases: []string{"보고형식", "결과 보고"},
		desc: "EVIDENCE:·UNVERIFIED: 보고 형식과 브랜치·커밋·PR 보고를 쓴다"},
	{key: "review_target", para: "대상 커밋", aliases: []string{"리뷰 대상"},
		desc: "리뷰 대상 커밋 SHA 를 쓴다", review: true},
	{key: "perspective", para: "관점", aliases: []string{"검토 관점", "리뷰 관점"},
		desc: "리뷰에서 볼 관점을 쓴다", review: true},
}

// promptTemplateKinds 는 prompt-template 종류이다 task|review|investigate(#98 이슈 3번).
var promptTemplateKinds = []string{"task", "review", "investigate"}

// contractHeaderItem 은 프롬프트 한 줄이 어떤 계약 항목인지 본다. 마크다운 제목
// (`## 목표`, `**목표**`)과 일반 줄(`- 목표: ...`)을 함께 처리한다.
func contractHeaderItem(line string) (contractItem, bool) {
	s := strings.TrimSpace(line)
	if s == "" {
		return contractItem{}, false
	}
	s = strings.Trim(s, "#*·-–— ")
	for _, item := range contractItems {
		for _, label := range append([]string{item.para}, item.aliases...) {
			if s == label || strings.HasPrefix(s, label+" ") || strings.HasPrefix(s, label+":") {
				return item, true
			}
		}
	}
	return contractItem{}, false
}

// missingPromptItems 는 프롬프트에 빠진 필수 항목을 대표 표기 목록으로 돌려준다.
// review 는 리뷰 전용 항목(대상 커밋·관점)까지 보고, verify 인자가 있으면 `검증` 항목을 인정한다.
func missingPromptItems(prompt, kind, verify string) []string {
	var missing []string
	for _, item := range contractItems {
		if item.review && kind != "review" {
			continue
		}
		if item.key == "verification" && verify != "" {
			continue
		}
		found := slices.ContainsFunc(strings.Split(prompt, "\n"), func(line string) bool {
			got, ok := contractHeaderItem(line)
			return ok && got.key == item.key
		})
		if !found {
			missing = append(missing, item.para)
		}
	}
	return missing
}

// contractError 는 enforce 검사에서 빠진 항목을 알리는 오류다.
func contractError(missing []string) error {
	return fmt.Errorf("프롬프트 계약 위반: 필수 항목이 빠졌습니다(%s). 각 항목을 `## 목표` 처럼 제목으로 적거나 `목표:` 처럼 줄머리에 적어라. "+
		"빈 틀은 `dok3orchestrator prompt-template task|review|investigate` 로 볼 수 있다", strings.Join(missing, "·"))
}

// contractCheck 는 프롬프트 계약을 검사한다(#98). mode 는 jobs.json prompt_contract 값이고,
// verify 는 위임 도구의 verify 인자다. enforce(기본)는 빠진 항목이 있으면 오류를 돌려주고,
// warn 은 통과시키되 검사 결과를 남긴다. off 는 아무것도 검사하지 않는다.
func contractCheck(mode, prompt, kind, verify string) (PromptContractReport, error) {
	var rep PromptContractReport
	switch mode {
	case contractOff:
		return rep, nil
	case contractWarn:
		rep.Missing = missingPromptItems(prompt, kind, verify)
		if len(rep.Missing) > 0 {
			rep.Warning = contractWarning(rep.Missing, verify)
		}
		return rep, nil
	default: // "" 도 enforce 로 본다
		if missing := missingPromptItems(prompt, kind, verify); len(missing) > 0 {
			return rep, contractError(missing)
		}
		return rep, nil
	}
}

// contractWarning 은 warn 등급에서 응답 Warning 에 넣을 문구다.
func contractWarning(missing []string, verify string) string {
	by := ""
	if verify != "" {
		by = " (검증은 verify 인자로 대체)"
	}
	return "프롬프트 계약 경고: 필수 항목이 빠졌습니다(" + strings.Join(missing, "·") + ")" + by +
		". 빈 틀은 `dok3orchestrator prompt-template task|review|investigate` 로 볼 수 있다"
}

// joinWarnings 는 응답의 기존 경고에 계약 경고를 덧붙인다. 겹침·빈 값은 피한다.
func joinWarnings(warn, contract string) string {
	switch {
	case strings.TrimSpace(contract) == "":
		return warn
	case strings.TrimSpace(warn) == "":
		return contract
	default:
		return warn + "\n" + contract
	}
}

// delegationKind 는 위임 성격을 계약 종류로 분류한다(#98). 읽기 전용은 리뷰·판정·조사 성향이므로
// 리뷰 전용 항목(대상 커밋·관점)까지 요구하고, 쓰기 위임은 작업 틀만 요구한다.
func delegationKind(readOnly bool) string {
	if readOnly {
		return "review"
	}
	return "task"
}

// contractArtifactName 은 위임 기록에 남길 계약 검사 결과 파일명이다(#98 이슈 5번).
// 보드 Task.Artifacts 에 파일 기록이 아닌 검사 결과 문자열을 담는다.
const contractArtifactName = "prompt_contract"

// contractRecordPath 는 warn 등급의 검사 결과를 위임 기록(Artifacts)에 남길 문자열이다.
func contractRecordPath(rep PromptContractReport) string {
	if rep.Warning == "" {
		return ""
	}
	return rep.Warning
}

// PromptTemplateKinds 는 prompt-template CLI 가 받는 종류이다(#98 이슈 3번).
var PromptTemplateKinds = promptTemplateKinds

// PromptTemplate 는 종류(task·review·investigate)별 위임 프롬프트 빈 틀을 클 돌려준다(#98).
func PromptTemplate(kind string) (string, error) {
	switch kind {
	case "task":
		return PromptTemplateTask, nil
	case "review":
		return PromptTemplateReview, nil
	case "investigate":
		return PromptTemplateInvestigate, nil
	default:
		return "", fmt.Errorf("prompt-template 종류는 %s 중 하나여야 합니다: %q", strings.Join(PromptTemplateKinds, "·"), kind)
	}
}

// autonomousExecutionBody 는 워커·부지휘자 자율 실행 원칙(#114, LeeYudok/skills#304) 본문이다.
// 위임 프롬프트 빈 틀과 작업자 기본 계약(withContractAppendix)에 공통으로 넣는다.
const autonomousExecutionBody = `1. 사용자 되묻기 금지: 지휘자가 배정한 작업은 사용자에게 착수 여부를 묻지 말고 즉시 실행·검증·회신한다.
2. 질의는 지휘자 경유: 범위·결정이 모호할 때는 사용자가 아닌 현 지휘자에게 보드(` + "`a2a_send_message`" + `)로 직접 질의한다.
3. 예외(사용자 개입): 승인 등급 C 등 사용자가 직접 결정·실행해야 하는 사안만 지휘자 또는 사용자에게 에스컬레이션한다.`

// 위임 계약 템플릿(#98 이슈 3번, #114). dok3orchestrator prompt-template <kind> 로 출력한다.
// 작성자가 `## 항목` 이나 `항목:` 으로 채우면 contractCheck 가 알아본다.

const contractTemplateCommon = `# 위임 프롬프트 틀

각 항목은 ` + "`## 목표`" + ` 처럼 제목으로 적거나 ` + "`목표:`" + ` 처럼 줄머리에 적는다.
계약 검사는 default enforce 이다. 빠진 항목이 있으면 위임이 거절된다.
jobs.json 의 ` + "`prompt_contract`" + ` 를 warn 으로 두면 경고로 통과되고, off 로 두면 검사하지 않는다.
검증 항목은 verify 인자로 대체할 수 있다.

## 자율 실행 원칙
` + autonomousExecutionBody + "\n\n"

// PromptTemplateTask 는 작업 위임용 빈 틀이다.
const PromptTemplateTask = contractTemplateCommon + `## 목표
(무엇이 끝나면 완료인가)

## 근거 자료
(읽을 파일·이슈·커밋·PR — 경로와 번호)

## 범위
(고칠 곳)

## 금지 구역
(건드리지 말 곳)

## 검증
(실행할 명령. verify 인자로 대체할 수 있다)

## 보고 형식
(EVIDENCE:·UNVERIFIED: 근거와 브랜치·커밋·PR 보고)
`

// PromptTemplateReview 는 리뷰 위임용 빈 틀이다. 대상 커밋·관점이 더 필요하다.
const PromptTemplateReview = contractTemplateCommon + `## 목표
(무엇을 판정하면 리뷰 완료인가)

## 근거 자료
(읽을 파일·이슈·커밋·PR — 경로와 번호)

## 대상 커밋
(리뷰 대상 커밋 SHA)

## 관점
(무엇을 볼 것인가)

## 범위
(볼 곳 / 고칠 곳이 아니라 판단 범위)

## 금지 구역
(건드리지 말 곳)

## 검증
(판정 근거로 돌릴 명령 또는 verify 인자)

## 보고 형식
(EVIDENCE:·UNVERIFIED: 근거와 LGTM 또는 지적 — 판정과 근거를 함께)
`

// PromptTemplateInvestigate 는 조사·분석 위임용 빈 틀이다.
const PromptTemplateInvestigate = contractTemplateCommon + `## 목표
(어떤 결론이 끝인가)

## 근거 자료
(읽을 파일·이슈·커밋·PR·로그 — 경로와 번호)

## 범위
(조사할 곳)

## 금지 구역
(건드리지 말 곳)

## 검증
(결론을 확인할 명령 또는 verify 인자)

## 보고 형식
(EVIDENCE:·UNVERIFIED: 근거로 결론과 확인 못 한 것을 구분)
`
