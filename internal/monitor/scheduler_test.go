package monitor

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

func TestBuildExposesSchedulerStatusWithoutLeakingPrompts(t *testing.T) {
	now := time.Date(2026, 12, 5, 4, 0, 0, 0, time.UTC)
	raw := board.Snapshot{
		Tasks: []board.Task{
			{
				TaskID:    "task-q1",
				Creator:   "user",
				Title:     "SECRET QUEUE TITLE",
				State:     "submitted",
				UpdatedAt: float64(now.Unix()),
				Queue: &board.TaskQueue{
					Approved:      false,
					Priority:      5,
					DependsOn:     []string{"task-prev"},
					Prompt:        "TOP SECRET PROMPT BODY",
					Cwd:           "/private/secret/repo",
					BlockedReason: board.ReasonAwaitingApproval,
					BlockedDetail: "사용자 승인 대기 중",
					Scope:         "sprint-108",
					IssueRef:      "#108",
				},
			},
		},
		Scheduler: &board.SchedulerState{
			EvaluatedAt:    float64(now.Unix()),
			Status:         board.ScheduleStatusBlocked,
			Reason:         board.ReasonAwaitingApproval,
			Detail:         "사용자 승인 대기 (1건)",
			Pending:        1,
			Blocked:        1,
			BlockedReasons: map[string]int{board.ReasonAwaitingApproval: 1},
			Scopes: []board.ScopeSummary{
				{Scope: "sprint-108", Total: 1, Pending: 1, AllDone: false},
			},
		},
	}

	got := Build(raw, []agents.Card{{ID: "agy", Name: "AGY"}}, now, DefaultStaleAfter)
	if got.Scheduler == nil {
		t.Fatal("monitor snapshot missing scheduler")
	}
	if got.Scheduler.Status != board.ScheduleStatusBlocked || got.Scheduler.Reason != board.ReasonAwaitingApproval {
		t.Fatalf("scheduler = %+v", got.Scheduler)
	}
	if len(got.Tasks) != 1 || got.Tasks[0].BlockedReason != board.ReasonAwaitingApproval || got.Tasks[0].Scope != "sprint-108" || got.Tasks[0].IssueRef != "#108" {
		t.Fatalf("task metadata = %+v", got.Tasks[0])
	}
	if got.Tasks[0].Approved == nil || *got.Tasks[0].Approved {
		t.Fatalf("approved = %v, want false", got.Tasks[0].Approved)
	}
	rawJSON, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	body := string(rawJSON)
	for _, secret := range []string{"SECRET QUEUE TITLE", "TOP SECRET PROMPT BODY", "/private/secret/repo"} {
		if strings.Contains(body, secret) {
			t.Fatalf("monitor snapshot leaked %q: %s", secret, body)
		}
	}
}
