package dispatch

import (
	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/claude"
)

// ToolSchema 는 MCP tools/list 항목이다
type ToolSchema struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

var (
	modeEnum   = []string{"auto", "accept-edits", "plan"}
	intentEnum = []string{"delegate", "review", "reply", "chat", "sync", "request_work", "rollcall", "progress_check"}
	stateEnum  = []string{"submitted", "working", "input-required", "completed", "failed", "canceled"}
)

// fromProp 은 위임 도구의 발신자 인자다. 생략하면 Dispatcher.Caller(없으면 user)로 기록한다
func fromProp() map[string]any {
	return map[string]any{"type": "string", "enum": agents.Senders(), "description": "보드에 기록할 발신자 (선택, 기본: 호출한 에이전트 또는 user)"}
}

func objectSchema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

// withJobProps 는 위임의 작업 관리 옵션(#60·#67·#68)을 스키마에 더한다
func withJobProps(props map[string]any) map[string]any {
	props["verify"] = strProp("완료 조건 검증 셸 명령. 작업 폴더에서 실행해 실패하면 출력을 붙여 같은 세션에서 다시 시도한다. 있으면 프롬프트 계약의 검증 항목을 대체한다(#98)")
	props["resume"] = enumProp([]string{"manual", "session"})
	props["max_attempts"] = map[string]any{"type": "integer", "description": "턴 시도 상한(1~10, 기본 3). 완료 표시 대기·검증 재시도·오류 재시도·재시작 후 재개를 합산한다"}
	props["until_done"] = map[string]any{"type": "boolean", "description": "기본 true(command 실행기는 false). 에이전트가 완료 표시(DOK3_DONE)를 남길 때까지 같은 세션에서 계속하게 한다"}
	props["fallback"] = map[string]any{"anyOf": []any{
		map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		map[string]any{"type": "string", "enum": []string{"none", "off"}},
	}, "description": "대체 에이전트 ID 목록 또는 \"none\". 생략하면 jobs.json default_fallback 을 쓴다. 시도를 다 쓰거나 사용량 한도·세션 재연결 실패면 같은 작업 ID 로 다음 에이전트에 넘긴다"}
	props["judge"] = enumProp([]string{"auto", "off"})
	props["require_evidence"] = map[string]any{"type": "boolean", "description": "기본 true(jobs.json require_evidence). 최종 답에 EVIDENCE 줄이 없으면 같은 세션에 근거를 다시 요구한다(#95)"}
	props["hold_lease"] = map[string]any{"type": "boolean", "description": "위임자가 지휘자면 작업이 도는 동안 리스를 만료 전에 갱신한다"}
	props["from_session"] = strProp("위임하는 대화형 세션 ID(선택, 기본: A2A_SESSION_ID). 주면 작업 기록에 남기고 완료 reply 를 그 세션 앞(to_session)으로 보낸다(#89)")
	return props
}

func enumProp(values []string) map[string]any {
	return map[string]any{"type": "string", "enum": values}
}

// Tools 는 Dispatcher.CallTool 이 처리하는 도구의 스키마 목록이다
func Tools() []ToolSchema {
	return append([]ToolSchema{
		poolTool(),
		roleTool(),
		handoffTool(),
		queueTool(),
		{
			Name:        "a2a_discover_agents",
			Description: "A2A Agent Card 목록(agy, codex, claude 및 동적 등록 에이전트), 명명 세션, 살아 있는 대화형 세션(heartbeat 기준, #89), 최근 태스크, 현재 오케스트레이터 지휘 리스, agents.json 경고를 조회합니다.",
			InputSchema: objectSchema(map[string]any{
				"cwd":      strProp("작업 디렉터리 또는 git 레포 경로로 살아 있는 대화형 세션을 거른다 (선택, #89)"),
				"agent_id": enumProp(agents.Senders()),
			}),
		},
		{
			Name:        "a2a_coordinator_lease",
			Description: "N-에이전트 오케스트레이터 지휘권 리스(status | check_absence | assign | claim | renew | heartbeat | handoff | accept | succeed | set_deputy | set_succession)를 coord.json 전용 flock과 expected_term CAS로 처리합니다(#103·#105·#107). 지휘자는 coord.json이 유일한 출처이며, 지휘권은 현 지휘자의 handoff 또는 운영자(user)의 assign 으로만 바뀌고 비지휘자의 force 요청은 거절됩니다. 마지막 heartbeat 뒤 coordinator_absent_after(기본 180s)가 지나면 revoked: absent 로 박탈·공지하고 지정 부지휘자 → 승인 승계 목록 순으로 승계합니다. 엄격 인증 모드에서는 2단계 인계(handoff→accept)와 #105 부재 승계(succeed)를 지원합니다. claim·handoff·만료 시 등록된 모든 에이전트 받은편지함에 sync 공지와 notify 이벤트를 남기며, active_agents 가 비면 실행 가능한 카드 전체로 채우고 coordinator_capable=false 대상은 force=true+reason 일 때만 허용해 coord.json·공지에 기록합니다.",
			InputSchema: objectSchema(map[string]any{
				"action":           enumProp([]string{"status", "assign", "claim", "renew", "heartbeat", "handoff", "accept", "succeed", "set_deputy", "set_succession", "check_absence"}),
				"agent_id":         strProp("실행 주체 에이전트 slug (엄격 모드에서는 인증 주체와 일치해야 함, status/check_absence 외에는 필요)"),
				"to_agent":         strProp("대상 에이전트 slug (assign/handoff/accept/set_deputy 전용, handoff 에서 생략 시 개방 이양 *, set_deputy 에서 생략 시 해제)"),
				"expected_term":    map[string]any{"type": "integer", "description": "CAS 검증용 현재 term 번호 (claim/renew/handoff/accept/succeed 필수)"},
				"ttl_seconds":      map[string]any{"type": "integer", "description": "리스 유효 시간(초, 기본 3600)"},
				"reason":           strProp("지정·승계·이양·부지휘자 사유 (coordinator_capable=false force 우회 시 필수)"),
				"active_agents":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "현재 활성 에이전트 풀 (비우면 실행 가능한 카드 전체로 자동 채움, 일부 누락 시 경고)"},
				"succession":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "운영자 사전 승인 승계 우선순위 목록 (set_succession 전용)"},
				"succession_order": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "운영자 사전 승인 승계 우선순위 목록 (set_succession 전용, 엄격 모드)"},
				"availability":     enumProp([]string{"available", "limited", "unavailable", "unknown"}),
				"resume_at":        strProp("가용성 재개 예정 시각 (RFC3339, heartbeat/renew 선택)"),
				"status_reason":    strProp("가용성 사유 (민감정보 제외, heartbeat/renew 선택)"),
				"force":            map[string]any{"type": "boolean", "description": "coordinator_capable=false 대상 강제 허용 (reason 필수). 비지휘자의 강제 승계는 항상 거절됨(#105)"},
			}, "action"),
		},
		{
			Name:        "a2a_delegate_to_agent",
			Description: "등록된 Agent Card의 executor 설정으로 에이전트에 작업을 위임합니다. ACP 상주 세션, Codex, Claude, Pi(멀티턴/세션 재개) 및 일반 CLI를 같은 경로로 실행합니다. 프롬프트 계약(#98·#114): prompt에 `## 목표`·근거 자료·범위·금지 구역·검증·보고 형식(EVIDENCE/UNVERIFIED)을 넣고, 리뷰면 대상 커밋 SHA·관점을 넣습니다. 빠지면 기본 enforce 로 거절되고 빠진 항목을 알려 줍니다. 워커 프롬프트에는 자율 실행 원칙(사용자 되묻기 금지·현 지휘자 보드 질의·예외만 에스컬레이션)과 보고 계약이 자동 부착됩니다. 빈 틀은 CLI prompt-template 을 쓰세요.",
			InputSchema: objectSchema(withJobProps(map[string]any{
				"worktree_base":   strProp("Git revision for a new task checkout (e.g. HEAD)"),
				"agent_id":        enumProp(agents.IDs()),
				"prompt":          strProp("에이전트에게 전달할 프롬프트/작업 지시"),
				"session_id":      strProp("이어갈 세션 ID (선택)"),
				"session_name":    strProp("acpx 스타일의 논리 세션 이름 (선택)"),
				"thread_id":       strProp("이어갈 Codex 스레드 ID (선택)"),
				"mode":            enumProp(modeEnum),
				"model":           strProp("세션에 적용할 모델 ID (선택)"),
				"permission_mode": enumProp(claude.PermissionModes),
				"sandbox":         enumProp([]string{"read-only", "workspace-write"}),
				"async":           map[string]any{"type": "boolean", "description": "true면 백그라운드 큐에 넣고 즉시 task_id 반환"},
				"cwd":             strProp("작업 디렉터리 (선택)"),
				"from_agent":      fromProp(),
			}), "agent_id", "prompt"),
		},
		{
			Name:        "acp_delegate_to_agy",
			Description: "ACP(상주 세션 풀·자동 재연결)를 통해 AGY에게 작업을 위임합니다. session_name(-s)과 async(--no-wait) 큐잉을 지원합니다. 위임 프롬프트 계약(#98)은 a2a_delegate_to_agent 설명을 따릅니다.",
			InputSchema: objectSchema(withJobProps(map[string]any{
				"worktree_base": strProp("Git revision for a new task checkout (e.g. HEAD)"),
				"prompt":        strProp("AGY에게 전달할 프롬프트/작업 지시"),
				"session_id":    strProp("이어갈 ACP 세션 ID (선택)"),
				"session_name":  strProp("acpx 스타일의 논리 세션 이름 (예: backend, docs)"),
				"mode":          enumProp(modeEnum),
				"model":         strProp("세션에 적용할 모델 ID (선택)"),
				"sandbox":       enumProp([]string{"read-only", "workspace-write", "danger-full-access"}),
				"async":         map[string]any{"type": "boolean", "description": "true면 백그라운드 큐에 넣고 즉시 task_id 반환(--no-wait)"},
				"cwd":           strProp("작업 디렉터리 (선택)"),
				"from_agent":    fromProp(),
			}), "prompt"),
		},
		{
			Name:        "a2a_delegate_to_codex",
			Description: "A2A 브리지를 통해 Codex(`codex exec --json`)에게 작업/리뷰를 위임합니다. session_name과 async 큐잉을 지원합니다. 위임 프롬프트 계약(#98)은 a2a_delegate_to_agent 설명을 따릅니다.",
			InputSchema: objectSchema(withJobProps(map[string]any{
				"worktree_base": strProp("Git revision for a new task checkout (e.g. HEAD)"),
				"prompt":        strProp("Codex에게 전달할 프롬프트/작업 지시"),
				"thread_id":     strProp("이어갈 Codex 스레드 ID (선택)"),
				"agent":         strProp("등록된 Codex 에이전트 ID (선택)"),
				"session_name":  strProp("acpx 스타일의 논리 세션 이름 (선택)"),
				"sandbox":       enumProp([]string{"read-only", "workspace-write", "danger-full-access"}),
				"async":         map[string]any{"type": "boolean", "description": "true면 백그라운드 큐에 넣고 즉시 task_id 반환"},
				"cwd":           strProp("작업 디렉터리 (선택)"),
				"from_agent":    fromProp(),
			}), "prompt"),
		},
		{
			Name:        "a2a_delegate_to_claude",
			Description: "A2A 브리지를 통해 Claude Code(`claude -p --output-format json`)에게 작업/리뷰를 위임합니다. 기본 permission_mode 는 plan(읽기 전용)입니다. 위임 프롬프트 계약(#98)은 a2a_delegate_to_agent 설명을 따릅니다.",
			InputSchema: objectSchema(withJobProps(map[string]any{
				"worktree_base":   strProp("Git revision for a new task checkout (e.g. HEAD)"),
				"prompt":          strProp("Claude Code에게 전달할 프롬프트/작업 지시"),
				"session_id":      strProp("이어갈 Claude Code 세션 ID (선택)"),
				"session_name":    strProp("acpx 스타일의 논리 세션 이름 (선택)"),
				"permission_mode": enumProp(claude.PermissionModes),
				"async":           map[string]any{"type": "boolean", "description": "true면 백그라운드 큐에 넣고 즉시 task_id 반환"},
				"cwd":             strProp("작업 디렉터리 (선택)"),
				"from_agent":      fromProp(),
			}), "prompt"),
		},
		{
			Name:        "acp_session_control",
			Description: "acpx 스타일의 ACP 세션 런타임 제어(status | cancel | set_mode | set_model | close)를 수행합니다.",
			InputSchema: objectSchema(map[string]any{
				"action":  enumProp([]string{"status", "cancel", "set_mode", "set_model", "close"}),
				"session": strProp("대상 세션 이름(session_name) 또는 session_id"),
				"mode":    enumProp(modeEnum),
				"model":   strProp("변경할 모델 ID (set_model 시)"),
				"cwd":     strProp("작업 디렉터리 (선택)"),
			}, "action"),
		},
		{
			Name:        "a2a_send_message",
			Description: "공유 A2A 메시지 보드에 다른 에이전트(agy, codex, claude) 앞으로 메시지/태스크를 남깁니다. to_session 을 주면 등록된 대화형 세션(a2a_register_session) 하나로만 라우팅되어 같은 에이전트의 여러 창 중 하나만 깨어납니다(#91). 메시지 계약(#102): delegate 는 목표·근거 자료·범위(물을 것)·제약·답 형식, review·reply 는 EVIDENCE(파일:줄·URL·커밋·명령)·UNVERIFIED 줄이 필요합니다. 빠지면 warnings·contract_missing 에 기록되고, jobs.json message_contract=enforce 면 거절됩니다. 답은 reply_to 로 원 메시지에 잇습니다.",
			InputSchema: objectSchema(map[string]any{
				"from_agent": fromProp(),
				"to_agent":   enumProp(agents.IDs()),
				"to_session": strProp("대상 대화형 세션 ID (선택, a2a_register_session 이 준 값). 주면 수신은 세션 단위로 라우팅된다"),
				"content":    strProp("전달할 메시지 본문"),
				"intent":     enumProp(intentEnum),
				"task_id":    strProp("연결할 태스크 ID (선택)"),
				"reply_to":   strProp("답하는 메시지 ID(선택). 주면 원 메시지의 task_id 를 이어 쓰고, to_agent 를 비우면 원 발신자에게 보낸다"),
			}, "content"),
		},
		{
			Name:        "a2a_register_session",
			Description: "대화형 에이전트 창 하나를 보드 세션 레지스트리에 등록·갱신(heartbeat)합니다(#89·#91). session_id 를 비우면 같은 에이전트·작업 폴더·이름의 열린 세션을 재사용하거나 새로 만듭니다.",
			InputSchema: objectSchema(map[string]any{
				"agent_id":   enumProp(agents.Senders()),
				"session_id": strProp("이 창의 세션 ID (선택, 생략하면 새로 발급)"),
				"name":       strProp("세션 이름 (선택, 같은 레포의 여러 창을 구분할 때 사용)"),
				"cwd":        strProp("창의 작업 폴더 또는 레포 경로 (선택, workspace 별칭, 기본: 현재 디렉터리)"),
				"workspace":  strProp("창의 작업 폴더 (선택, 기본: 현재 디렉터리)"),
				"from_agent": fromProp(),
			}, "agent_id"),
		},
		{
			Name:        "a2a_list_sessions",
			Description: "등록된 대화형 에이전트 세션 목록을 조회합니다(#89·#91). cwd(또는 git toplevel)·agent_id·alive_only 로 걸러 대기 중인 창을 찾아 to_session 으로 보낼 때 씁니다.",
			InputSchema: objectSchema(map[string]any{
				"include_closed": map[string]any{"type": "boolean", "description": "닫힌 세션 포함 (기본 false)"},
				"alive_only":     map[string]any{"type": "boolean", "description": "heartbeat 기준 살아 있는 세션만 조회 (기본 false)"},
				"agent_id":       enumProp(agents.Senders()),
				"cwd":            strProp("이 경로(또는 같은 git toplevel)에서 작업 중인 세션만 조회 (선택)"),
			}),
		},
		{
			Name:        "a2a_close_session",
			Description: "대화형 에이전트 세션을 닫힘 처리합니다(#91). 창을 닫을 때 대기 목록에서 빼 두면 라우팅이 헷갈리지 않습니다.",
			InputSchema: objectSchema(map[string]any{
				"session_id": strProp("닫을 세션 ID"),
			}, "session_id"),
		},
		{
			Name:        "a2a_wait_message",
			Description: "대상 앞으로 메시지가 올 때까지 보드를 폴링해 기다립니다(Long-Poll, #91). 대화형 AGY 창이 이 도구를 백그라운드 태스크로 한 번 띄워 두면, 다른 에이전트가 메시지를 보내는 순간 태스크가 끝나며 사용자 입력 없이 깨어납니다. 기다린 시간 뒤에도 메시지가 없으면 timed_out=true 로 돌아옵니다.",
			InputSchema: objectSchema(map[string]any{
				"session_id":      strProp("대기할 대화형 세션 ID (선택)"),
				"agent_id":        enumProp(agents.Senders()),
				"timeout_ms":      map[string]any{"type": "integer", "description": "최대 대기 시간(밀리초, 0~600000, 기본 30000)"},
				"timeout_seconds": map[string]any{"type": "integer", "description": "최대 대기 시간(초, 0~600). timeout_ms 가 있으면 무시"},
				"unread_only":     map[string]any{"type": "boolean", "description": "기본 true. 읽은 메시지는 대기 대상에서 뺍니다"},
				"mark_read":       map[string]any{"type": "boolean", "description": "기본 true. 돌려준 메시지를 읽음 처리합니다"},
				"from_agent":      fromProp(),
			}),
		},
		{
			Name:        "a2a_receive_messages",
			Description: "공유 A2A 메시지 보드에서 특정 에이전트(agy, codex, claude) 또는 대화형 세션(session_id) 앞으로 도착한 메시지를 읽습니다. session_id 를 주면 자기 세션 앞(to_session) 메시지와 종류 전체 앞 메시지를 함께 돌려줍니다(#89). 최대 20건이며 기본은 가장 최근 20건(order=newest)입니다.",
			InputSchema: objectSchema(map[string]any{
				"agent_id":    enumProp(agents.Senders()),
				"session_id":  strProp("수신할 대화형 세션 ID (선택). 주면 자기 세션 앞 메시지와 종류 전체 앞 메시지를 함께 본다(#89)"),
				"unread_only": map[string]any{"type": "boolean"},
				"mark_read":   map[string]any{"type": "boolean"},
				"order":       map[string]any{"type": "string", "enum": []string{"newest", "oldest"}, "description": "20건을 넘을 때 고를 쪽. newest(기본)=가장 최근, oldest=가장 오래된"},
			}),
		},
		{
			Name:        "a2a_task_status",
			Description: "공유 A2A 태스크 상세 조회, 상태 갱신(canceled 지정 시 실행 중 작업 즉시 취소), 또는 필터 조회(mine=true·creator·assignee·state로 내가 맡긴 작업 요약 및 목록 조회)를 수행합니다.",
			InputSchema: objectSchema(map[string]any{
				"task_id":    map[string]any{"type": "string", "description": "조회하거나 상태를 바꿀 태스크 ID (생략 시 목록 조회)"},
				"state":      enumProp(append(append([]string{}, stateEnum...), "active", "suspended")),
				"mine":       map[string]any{"type": "boolean", "description": "true면 호출자(from_agent 또는 A2A_AGENT_ID)가 맡긴 작업만 요약(working/suspended/completed/input_required/failed/canceled)과 함께 조회(#100)"},
				"creator":    strProp("특정 위임자(creator)가 맡긴 작업만 필터링"),
				"assignee":   strProp("특정 담당자(assignee)의 작업만 필터링"),
				"from_agent": fromProp(),
				"limit":      map[string]any{"type": "integer", "description": "목록 최대 건수 (1~200, 기본 20)"},
			}),
		},
	}, append(workflowTools(), assignmentTools()...)...)
}
