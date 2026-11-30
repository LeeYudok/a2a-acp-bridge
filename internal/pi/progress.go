package pi

import (
	"context"
	"encoding/json"

	"github.com/LeeYudok/dok3orchestrator/internal/turnwatch"
)

func observeEvent(ctx context.Context, line []byte) {
	var event struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	}
	if json.Unmarshal(line, &event) != nil {
		return
	}
	switch event.Type {
	case "session":
		turnwatch.Report(ctx, event.ID)
	case "message_start", "message_update", "message_end", "tool_execution_start", "tool_execution_update", "tool_execution_end", "turn_start", "turn_end", "agent_end":
		turnwatch.Report(ctx, "")
	}
}
