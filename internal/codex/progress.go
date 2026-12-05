package codex

import (
	"context"
	"encoding/json"

	"github.com/LeeYudok/dok3orchestrator/internal/turnwatch"
)

func observeEvent(ctx context.Context, line []byte) {
	var event struct {
		Type     string `json:"type"`
		ThreadID string `json:"thread_id"`
	}
	if json.Unmarshal(line, &event) != nil {
		return
	}
	switch event.Type {
	case "thread.started":
		turnwatch.Report(ctx, event.ThreadID)
	case "turn.started", "turn.completed", "item.started", "item.updated", "item.completed", "event_msg", "token_count":
		turnwatch.Report(ctx, "")
	}
}
