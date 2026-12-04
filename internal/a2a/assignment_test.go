package a2a

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

func TestA2ARequestWorkRollcallAndMonitorRoutes(t *testing.T) {
	t.Setenv("A2A_AGENTS_FILE", filepath.Join(t.TempDir(), "agents.json"))
	t.Setenv("A2A_JOBS_FILE", filepath.Join(t.TempDir(), "jobs.json"))
	b := board.New(filepath.Join(t.TempDir(), "board.json"))
	if _, err := b.ClaimCoordinator("claude", 0, time.Hour, "지휘", []string{"claude", "agy", "codex"}, false, map[string]board.AgentEligibility{
		"claude": {Registered: true, Available: true, CoordinatorCapable: true},
		"agy":    {Registered: true, Available: true, CoordinatorCapable: true},
		"codex":  {Registered: true, Available: true, CoordinatorCapable: true},
	}, []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	d := &dispatch.Dispatcher{Board: b, DefaultCwd: t.TempDir()}
	srv := httptest.NewServer(NewMux(d))
	defer srv.Close()

	post := func(method string, params map[string]any) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		resp, err := http.Post(srv.URL+"/a2a", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("POST %s: %v", method, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST %s status = %d, want 200", method, resp.StatusCode)
		}
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode %s: %v", method, err)
		}
		return out
	}

	post("a2a/request_work", map[string]any{
		"action": "request", "from_agent": "agy", "session": "agy-http", "capabilities": []string{"구현"},
	})
	post("a2a/rollcall", map[string]any{
		"action": "start", "from_agent": "claude", "targets": []string{"agy", "codex"},
	})

	resp, err := http.Get(srv.URL + "/monitor/snapshot")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /monitor/snapshot = %d", resp.StatusCode)
	}
	var snap map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		t.Fatal(err)
	}
	if _, ok := snap["idle_session_count"]; !ok {
		t.Fatalf("monitor snapshot missing idle_session_count: %v", snap)
	}
	if reqs, _ := snap["pending_work_requests"].([]any); len(reqs) != 1 {
		t.Fatalf("pending_work_requests = %v, want 1", snap["pending_work_requests"])
	}
	if rcs, _ := snap["rollcalls"].([]any); len(rcs) != 1 {
		t.Fatalf("rollcalls = %v, want 1", snap["rollcalls"])
	}
}
