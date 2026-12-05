package dispatch

import (
	"context"
)

// AgyDelegateResult 는 acp_delegate_to_agy 응답이다
type AgyDelegateResult struct {
	Agent         string              `json:"agent"`
	Protocol      string              `json:"protocol"`
	SessionID     string              `json:"session_id"`
	SessionName   string              `json:"session_name,omitempty"`
	TaskID        string              `json:"task_id,omitempty"`
	GroupID       string              `json:"group_id,omitempty"`
	ReviewGroup   *ReviewGroupSummary `json:"review_group,omitempty"`
	Response      string              `json:"response"`
	ToolCalls     []string            `json:"tool_calls"`
	StopReason    string              `json:"stop_reason"`
	ReusedProcess bool                `json:"reused_process"`
	BoardWarning  string              `json:"board_warning,omitempty"`
	Async         bool                `json:"async,omitempty"`
	extra         jobTurn             // 실행기별 부가 정보(Codex 메시지·비용·모델). 결과 변환에만 쓴다
	recovered     bool                // 런타임 오류 뒤 재시도로 끝났다
}

const agyProtocol = "ACP-stdio-jsonrpc-2.0"

type agyTurn struct {
	from, fromSession, cwd, prompt, sid, sessionName, mode, model, taskID string
	// env 는 자식 프로세스에 덧붙일 환경변수다. 리뷰 작업의 임시 폴더(TMPDIR·GOCACHE)를 여는 데 쓴다(#96).
	env        []string
	newSession bool
}

func (d *Dispatcher) callDelegateAgy(ctx context.Context, args map[string]any) (AgyDelegateResult, error) {
	pool, err := d.pool()
	if err != nil {
		return AgyDelegateResult{}, err
	}
	return d.delegateACP(ctx, "agy", pool, args)
}
