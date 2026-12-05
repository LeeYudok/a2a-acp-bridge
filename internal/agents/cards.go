// Package agents 는 브리지가 아는 에이전트의 A2A Agent Card 를 정의한다.
package agents

import "github.com/LeeYudok/dok3orchestrator/internal/board"

// Skill 은 A2A Agent Card 의 개별 역량 항목이다
type Skill struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Executor 는 에이전트 실행기 설정이다
type Executor struct {
	Type       string   `json:"type"`
	Command    []string `json:"command"`
	PromptMode string   `json:"prompt_mode,omitempty"`
}

// Card 는 A2A 표준 에이전트 메타데이터다
type Card struct {
	Model                 string          `json:"model,omitempty"`
	Icon                  string          `json:"icon,omitempty"`
	Availability          string          `json:"availability"`
	ResumeAt              string          `json:"resume_at,omitempty"`
	StatusReason          string          `json:"status_reason,omitempty"`
	AvailabilityUpdatedAt string          `json:"availability_updated_at,omitempty"`
	CoordinatorCapable    bool            `json:"coordinator_capable"`
	Family                string          `json:"family,omitempty"`
	QuotaGroup            string          `json:"quota_group,omitempty"`
	ID                    string          `json:"id"`
	Name                  string          `json:"name"`
	Version               string          `json:"version"`
	Protocols             []string        `json:"protocols"`
	Endpoint              string          `json:"endpoint"`
	Capabilities          map[string]bool `json:"capabilities"`
	Skills                []Skill         `json:"skills"`
	Executor              *Executor       `json:"executor,omitempty"`
	Executable            bool            `json:"executable"`
	Command               []string        `json:"command,omitempty"`
}

// Discovery 는 a2a_discover_agents 도구와 /.well-known/agent.json 의 응답이다
type Discovery struct {
	Coordinator       *board.CoordinatorLease `json:"coordinator,omitempty"`
	CoordinatorStatus string                  `json:"coordinator_status,omitempty"`
	Pool              board.PoolStatus        `json:"pool"`
	FreeSlots         *SlotSummary            `json:"free_slots,omitempty"`
	Protocol          string                  `json:"protocol"`
	Workspace         string                  `json:"workspace"`
	Agents            []Card                  `json:"agents"`
	Sessions          []board.NamedSession    `json:"sessions"`
	AgentSessions     []board.AgentSession    `json:"agent_sessions"`
	RecentTasks       []board.Task            `json:"recent_tasks"`
	RegistryWarnings  []RegistryWarning       `json:"registry_warnings,omitempty"`
}

// Discover 는 Agent Card 목록에 열린 명명 세션과 최근 태스크를 붙여 반환한다
func Discover(workspace string, sessions []board.NamedSession, recent []board.Task) Discovery {
	if sessions == nil {
		sessions = []board.NamedSession{}
	}
	if recent == nil {
		recent = []board.Task{}
	}
	cards, warnings := CardsWithWarnings()
	return Discovery{
		Protocol:         "A2A/1.0 + ACP/1.0",
		Workspace:        workspace,
		Agents:           cards,
		Sessions:         sessions,
		AgentSessions:    []board.AgentSession{},
		RecentTasks:      recent,
		RegistryWarnings: warnings,
	}
}

func builtinCards() []Card {
	return []Card{
		{
			ID:        "agy",
			Family:    "agy",
			Model:     "auto",
			Icon:      "antigravity",
			Name:      "Google Antigravity (AGY)",
			Version:   "1.5.14",
			Protocols: []string{"ACP-stdio-jsonrpc-2.0", "A2A-1.0", "MCP"},
			Endpoint:  "agy acp",
			Capabilities: map[string]bool{
				"streaming":          true,
				"session_resume":     true,
				"session_pool":       true,
				"cooperative_cancel": true,
				"runtime_mode_model": true,
				"async_queue":        true,
				"embedded_context":   true,
				"multi_turn":         true,
			},
			Skills: []Skill{
				{ID: "code-generation", Name: "코드 작성 및 리팩터링"},
				{ID: "architecture-review", Name: "설계 및 아키텍처 검증"},
				{ID: "acp-session", Name: "ACP 상주 세션·취소·모드 제어"},
			},
			Executor: &Executor{Type: "acp", Command: []string{"agy", "acp", "--dangerously-skip-permissions"}},
		},
		{
			ID:        "codex",
			Family:    "codex",
			Model:     "auto",
			Icon:      "codex",
			Name:      "OpenAI Codex CLI",
			Version:   "0.170.0",
			Protocols: []string{"Codex-JSONL-exec", "Codex-app-server", "A2A-1.0", "MCP"},
			Endpoint:  "codex exec --json",
			Capabilities: map[string]bool{
				"streaming":      true,
				"session_resume": true,
				"async_queue":    true,
				"code_review":    true,
				"multi_turn":     true,
			},
			Skills: []Skill{
				{ID: "code-review", Name: "교차 코드 리뷰 및 버그 탐지"},
				{ID: "task-execution", Name: "비대화형 작업 수행 및 검증"},
				{ID: "thread-resume", Name: "스레드 기반 다중 턴 협업"},
			},
			Executor: &Executor{Type: "codex", Command: []string{"codex"}},
		},
		{
			ID:        "claude",
			Family:    "claude",
			Model:     "auto",
			Icon:      "claude",
			Name:      "Claude Code",
			Version:   "2.1.330",
			Protocols: []string{"Claude-Code-print-json", "A2A-1.0", "MCP"},
			Endpoint:  "claude -p --output-format json",
			Capabilities: map[string]bool{
				"async_queue":     true,
				"board_messaging": true,
				"code_review":     true,
				"multi_turn":      true,
				"session_resume":  true,
			},
			Skills: []Skill{
				{ID: "code-review", Name: "교차 코드 리뷰 및 구조 개선"},
				{ID: "task-execution", Name: "보드 요청 수행 및 이어받기"},
			},
			Executor: &Executor{Type: "claude", Command: []string{"claude"}},
		},
	}
}
