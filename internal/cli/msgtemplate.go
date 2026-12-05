package cli

import (
	"fmt"
	"sort"
	"strings"
)

// msgTemplates 는 보드 메시지 계약(#102)을 채우는 빈 틀이다. 이름표는 board.CheckMessageContract 가 찾는 것과 같다.
var msgTemplates = map[string]string{
	"question": `## 목표
<무엇을 결정하거나 끝내야 하는가, 한두 줄>

## 근거 자료
- <직접 확인할 파일:줄·명령·이슈·커밋·메시지 ID>

## 물을 것
1. <결정 1 — 선택지 A/B/C 와 각각의 결과>
2. <결정 2>

## 제약
- <건드리면 안 되는 범위·금지 구역·시간·쓰기 금지>

## 답 형식
같은 task_id 로 reply_to 를 달아 답한다.
DECISION-1: <선택과 이유>
DECISION-2: <선택과 이유>
EVIDENCE: <직접 확인한 파일:줄, 명령과 결과, 커밋 SHA, URL>
UNVERIFIED: <확인 못 한 것과 이유, 없으면 없음>
`,
	"review": `VERDICT: <LGTM | ISSUE>

DECISION: <머지 가능 여부와 조건>

EVIDENCE:
- <리뷰한 커밋 SHA>
- <파일:줄 — 지적 내용과 재현 입력>
- <실행한 명령과 결과(예: ` + "`go test -race ./...`" + ` 통과)>

UNVERIFIED: <확인 못 한 것과 이유, 없으면 없음>
`,
	"reply": `DECISION: <요청받은 결정, 결정 요청이 없었으면 "결정 요청 없음">

EVIDENCE:
- <직접 확인한 파일:줄, 명령과 결과, 커밋 SHA, URL, 메시지 ID>

UNVERIFIED: <확인 못 한 것과 이유, 없으면 없음>
`,
	"request_work": `에이전트: <agent_id>
세션: <session_name>
할 수 있는 일: 구현, 리뷰, 조사
남은 사용량: <알 수 있는 범위, 예: 80% 또는 unknown>
진행 중 작업 수: 0
미완 항목: <원래 작업의 리뷰 지적·UNVERIFIED, 없으면 없음>
`,
	"rollcall": `상태: <working | idle | blocked>
지금 하는 일: <현재 작업 또는 결과 지점>
막힌 것: <막힌 이유, 없으면 없음>
남은 사용량: <예: 80% 또는 unknown>
미완 항목: <원래 작업의 미완 항목, 없으면 없음>

EVIDENCE:
- <직접 확인한 파일:줄, 명령 결과, 커밋 SHA>

UNVERIFIED: <확인 못 한 것과 이유, 없으면 없음>
`,
}

func runMsgTemplateCmd(rest []string) error {
	names := make([]string, 0, len(msgTemplates))
	for k := range msgTemplates {
		names = append(names, k)
	}
	sort.Strings(names)
	if len(rest) != 1 {
		return fmt.Errorf("msg-template: 틀 이름이 하나 필요합니다 (%s)", strings.Join(names, " | "))
	}
	tpl, ok := msgTemplates[rest[0]]
	if !ok {
		return fmt.Errorf("msg-template: 알 수 없는 틀 %q (%s)", rest[0], strings.Join(names, " | "))
	}
	fmt.Print(tpl)
	return nil
}
