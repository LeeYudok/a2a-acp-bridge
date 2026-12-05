package dispatch

import "github.com/LeeYudok/dok3orchestrator/internal/agents"

func assignmentTools() []ToolSchema {
	return []ToolSchema{
		{
			Name:        "a2a_request_work",
			Description: "양방향 일 배정(pull, #112): 팀원이 지휘자에게 일을 요청(request)하거나 대기 상태 조회(status), 3분 미응답 점검·알림(check_timeouts), 미응답 시 담당 없는 우선순위 이슈 자율 집기(claim), 지휘자 금지 범위 설정(forbid)을 처리합니다.",
			InputSchema: objectSchema(map[string]any{
				"action":           enumProp([]string{"request", "status", "check_timeouts", "claim", "forbid"}),
				"from_agent":       fromProp(),
				"to_agent":         enumProp(agents.Senders()),
				"session":          strProp("요청하는 세션 이름 또는 ID (선택)"),
				"capabilities":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "할 수 있는 일 목록 (예: 구현, 리뷰, 조사)"},
				"remaining_quota":  strProp("남은 사용량(알 수 있는 범위, 예: 80%)"),
				"active_tasks":     map[string]any{"type": "integer", "description": "현재 들고 있는 작업 수 (생략 시 보드에서 자동 집계)"},
				"pending_items":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "원래 작업에 남은 리뷰 지적·UNVERIFIED 미완 항목 (있으면 우선 처리)"},
				"note":             strProp("추가 메모 (선택)"),
				"request_id":       strProp("대상 일 요청 ID (claim 시 선택, 생략 시 최근 unanswered 요청)"),
				"status_filter":    enumProp([]string{"pending", "answered", "unanswered", "self_claimed"}),
				"response_timeout": strProp("지휘자 응답 제한 시간 (예: 3m, 기본 jobs.json 또는 3m)"),
				"candidates":       map[string]any{"type": "array", "description": "자율 집기 후보 이슈 목록(테스트·오프라인용, 생략 시 gh issue list 조회)"},
				"forbidden_issues": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "지휘자가 자율 집기에서 금지할 이슈 번호 목록 (forbid 전용)"},
				"forbidden_scopes": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "지휘자가 자율 집기에서 금지할 파일·범위 키워드 목록 (forbid 전용)"},
				"cwd":              strProp("GitHub CLI 실행 디렉터리 (claim 시 선택)"),
			}),
		},
		{
			Name:        "a2a_rollcall",
			Description: "지휘자 점호·진척 확인(#112): 등록된 세션에 상태·막힘·남은 사용량·유휴 여부를 질의(start)하고 #102 형식(EVIDENCE·UNVERIFIED) 응답을 보드 상태와 대조(respond), 3분 무응답(unresponsive) 판정(check), 10분 이상 무갱신 working 작업 진척 확인(progress_check)을 수행합니다.",
			InputSchema: objectSchema(map[string]any{
				"action":               enumProp([]string{"start", "status", "respond", "check", "progress_check"}),
				"from_agent":           fromProp(),
				"rollcall_id":          strProp("조회·응답할 점호 ID (생략 시 가장 최근 점호)"),
				"targets":              map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "점호 대상 에이전트 ID 목록 (생략 시 발신자 외 등록 에이전트와 열린 세션 전체)"},
				"session":              strProp("응답하는 세션 이름 (respond 시 선택)"),
				"content":              strProp("점호 응답 본문 (respond 시 사용, #102 EVIDENCE·UNVERIFIED 포함)"),
				"reported_state":       enumProp([]string{"working", "idle", "blocked"}),
				"current_work":         strProp("지금 하는 일 또는 결과 지점 (respond 시 선택)"),
				"blocker":              strProp("막힌 이유 (respond 시 선택)"),
				"remaining_quota":      strProp("남은 사용량 (respond 시 선택)"),
				"pending_items":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "원래 작업 미완 항목 (respond 시 선택)"},
				"timeout":              strProp("무응답 판정 시간 (예: 3m, 기본 jobs.json 또는 3m)"),
				"progress_check_after": strProp("working 작업 무갱신 진척 확인 기준 시간 (예: 10m)"),
			}),
		},
	}
}
