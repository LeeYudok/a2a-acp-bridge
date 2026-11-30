package dispatch

import (
	"context"
)

// AgyDelegateResult 는 acp_delegate_to_agy 응답이다
type AgyDelegateResult struct {
	Agent         string   `json:"agent"`
	Protocol      string   `json:"protocol"`
	SessionID     string   `json:"session_id"`
	SessionName   string   `json:"session_name,omitempty"`
	TaskID        string   `json:"task_id,omitempty"`
	Response      string   `json:"response"`
	ToolCalls     []string `json:"tool_calls"`
	StopReason    string   `json:"stop_reason"`
	ReusedProcess bool     `json:"reused_process"`
	BoardWarning  string   `json:"board_warning,omitempty"`
	Async         bool     `json:"async,omitempty"`
}

const agyProtocol = "ACP-stdio-jsonrpc-2.0"

type agyTurn struct {
	from, cwd, prompt, sid, sessionName, mode, model, taskID string
}

func (d *Dispatcher) callDelegateAgy(ctx context.Context, args map[string]any) (AgyDelegateResult, error) {
	pool, err := d.pool()
	if err != nil {
		return AgyDelegateResult{}, err
	}
	return d.delegateACP(ctx, "agy", pool, args)
}
