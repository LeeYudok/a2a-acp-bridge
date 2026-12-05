package monitor

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

func TestBuildDerivesAgentStateAndHidesMessageBodies(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	raw := board.Snapshot{
		Tasks: []board.Task{
			{TaskID: "task-codex", Assignee: "codex", Creator: "agy", Title: "bridge monitor", State: "working", SessionRef: "sess-codex", UpdatedAt: float64(now.Add(-time.Minute).UnixNano()) / 1e9},
			{TaskID: "task-agy-old", Assignee: "agy", Creator: "codex", Title: "stale job", State: "working", UpdatedAt: float64(now.Add(-10*time.Minute).UnixNano()) / 1e9},
			{TaskID: "task-claude", Assignee: "claude", Creator: "agy", Title: "failed review", State: "failed", UpdatedAt: float64(now.Add(-2*time.Minute).UnixNano()) / 1e9},
			{TaskID: "task-completed", Assignee: "codex", Creator: "agy", Title: "finished", State: "completed", UpdatedAt: float64(now.Add(-20*time.Minute).UnixNano()) / 1e9},
		},
		Messages: []board.Message{{MessageID: "msg-secret", Content: "SECRET PROMPT BODY", CreatedAt: float64(now.Unix())}},
		Sessions: []board.NamedSession{{Name: "review", Agent: "claude", SessionID: "sess-claude", Cwd: "/private/work", UpdatedAt: float64(now.Add(-time.Minute).UnixNano()) / 1e9}},
		Coordinator: &board.CoordinatorLease{
			Leader: "agy", Term: 3, LeaseUntil: float64(now.Add(time.Hour).UnixNano()) / 1e9,
			UpdatedAt: float64(now.Add(-time.Minute).UnixNano()) / 1e9, ActiveAgents: []string{"agy", "codex"},
		},
	}
	cards := []agents.Card{{ID: "agy", Name: "AGY"}, {ID: "codex", Name: "Codex"}, {ID: "claude", Name: "Claude"}}
	got := Build(raw, cards, now, 5*time.Minute)

	states := map[string]string{}
	for _, agent := range got.Agents {
		states[agent.ID] = agent.State
	}
	if states["agy"] != "stale" || states["codex"] != "working" || states["claude"] != "failed" {
		t.Fatalf("agent states = %#v, want agy=stale codex=working claude=failed", states)
	}
	if len(got.Tasks) != 4 || got.Tasks[0].TaskID != "task-codex" {
		t.Fatalf("tasks = %#v, want newest first", got.Tasks)
	}
	if got.Coordinator == nil || got.Coordinator.Status != "active" || got.Coordinator.Leader != "agy" {
		t.Fatalf("coordinator = %#v", got.Coordinator)
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	body := string(encoded)
	for _, leaked := range []string{"SECRET PROMPT BODY", "bridge monitor", "stale job", "failed review", "/private/work", "sess-codex", "sess-claude", "msg-secret"} {
		if strings.Contains(body, leaked) {
			t.Fatalf("monitor response leaked %q: %s", leaked, body)
		}
	}
}

func TestBuildReturnsEmptySlices(t *testing.T) {
	got := Build(board.Snapshot{}, []agents.Card{{ID: "codex", Name: "Codex"}}, time.Now(), 0)
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	for _, want := range []string{`{"coordinator":{"status":"vacant"`, `"tasks":[]`, `"sessions":[]`} {
		if !strings.Contains(string(encoded), want) {
			t.Fatalf("JSON = %s, missing %s", encoded, want)
		}
	}
	if !strings.HasPrefix(string(encoded), `{"coordinator":`) {
		t.Fatalf("monitor snapshot JSON 맨 위가 coordinator 아님: %s", encoded)
	}
	if got.StaleAfterSeconds != int(DefaultStaleAfter/time.Second) {
		t.Fatalf("stale_after_seconds = %d, want %d", got.StaleAfterSeconds, int(DefaultStaleAfter/time.Second))
	}
}

func TestBuildKeepsStaleWorkingTaskVisibleAfterNewerCompletion(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	raw := board.Snapshot{Tasks: []board.Task{
		{TaskID: "old-working", Assignee: "codex", State: " Working ", UpdatedAt: float64(now.Add(-10*time.Minute).UnixNano()) / 1e9},
		{TaskID: "new-completed", Assignee: "codex", State: "completed", UpdatedAt: float64(now.Add(-time.Minute).UnixNano()) / 1e9},
	}}
	got := Build(raw, []agents.Card{{ID: "codex", Name: "Codex"}}, now, 5*time.Minute)
	agent := got.Agents[0]
	if agent.State != "stale" || agent.CurrentTaskID != "old-working" {
		t.Fatalf("agent = %#v, want stale old-working", agent)
	}
}

func TestSnapshotAvailabilityJSON(t *testing.T) {
	cards := []agents.Card{{
		ID: "claude", Availability: "limited", ResumeAt: "2026-11-23T02:00:00+09:00",
		AvailabilityUpdatedAt: "2026-11-22T10:00:00Z", StatusReason: "API quota",
		CoordinatorCapable: true,
	}}
	now := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	payload, err := json.Marshal(Build(board.Snapshot{}, cards, now, DefaultStaleAfter))
	if err != nil {
		t.Fatal(err)
	}
	var response struct {
		Agents []map[string]any
	}
	if err := json.Unmarshal(payload, &response); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"availability": "limited", "resume_at": cards[0].ResumeAt,
		"availability_updated_at": cards[0].AvailabilityUpdatedAt,
		"status_reason":           "API quota", "coordinator_capable": true, "state": "idle",
	}
	for field, value := range want {
		if got := response.Agents[0][field]; got != value {
			t.Errorf("%s = %v, want %v", field, got, value)
		}
	}
}

func TestBuildOrdersCoordinatorFirstAndShowsRoleMetadata(t *testing.T) {
	now := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	raw := board.Snapshot{
		Tasks:       []board.Task{{TaskID: "active", Assignee: "busy", State: "working", UpdatedAt: float64(now.Unix())}},
		Coordinator: &board.CoordinatorLease{Leader: "leader", LeaseUntil: float64(now.Add(time.Minute).Unix())},
		Roles:       map[string]board.AgentRole{"leader": {Role: "Review lead", UpdatedAt: now.Format(time.RFC3339), UpdatedBy: "user"}},
	}
	out := Build(raw, []agents.Card{{ID: "busy"}, {ID: "leader", Family: "claude", Model: "example", Icon: "claude"}}, now, DefaultStaleAfter)
	got := out.Agents[0]
	if got.ID != "leader" || got.Role != "Review lead" || got.RoleUpdatedAt != now.Format(time.RFC3339) ||
		got.Family != "claude" || got.Model != "example" || got.Icon != "claude" {
		t.Fatalf("first agent = %+v", got)
	}
	payload, err := json.Marshal(out.Agents[1])
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"role", "role_updated_at", "family", "model", "icon"} {
		if strings.Contains(string(payload), `"`+field+`"`) {
			t.Errorf("optional field %q present in %s", field, payload)
		}
	}
}
