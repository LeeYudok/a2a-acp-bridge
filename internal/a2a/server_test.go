package a2a

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3-orchestrator/internal/acp"
	"github.com/LeeYudok/dok3-orchestrator/internal/board"
	"github.com/LeeYudok/dok3-orchestrator/internal/dispatch"
)

func TestAgentCardAndControlEndpoints(t *testing.T) {
	d := &dispatch.Dispatcher{Board: board.New(filepath.Join(t.TempDir(), "board.json")), Pool: acp.NewSessionPool(nil), DefaultCwd: t.TempDir()}
	srv := httptest.NewServer(NewMux(d))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/.well-known/agent.json")
	if err != nil {
		t.Fatalf("GET /.well-known/agent.json 실패: %v", err)
	}
	resp.Body.Close()
	if got, want := resp.StatusCode, http.StatusOK; got != want {
		t.Fatalf("GET 상태코드 = %d, 원하는 값 %d", got, want)
	}

	cases := []struct {
		body string
		want int
	}{
		{`{"jsonrpc":"2.0","id":10,"method":"acp/control","params":{"action":"status"}}`, http.StatusOK},
		{`{"jsonrpc":"2.0","id":11,"method":"no/such"}`, http.StatusBadRequest},
		{`not json`, http.StatusBadRequest},
	}
	for _, c := range cases {
		postResp, err := http.Post(srv.URL+"/a2a", "application/json", bytes.NewBufferString(c.body))
		if err != nil {
			t.Fatalf("POST /a2a 실패: %v", err)
		}
		postResp.Body.Close()
		if postResp.StatusCode != c.want {
			t.Fatalf("POST %s 상태코드 = %d, 원하는 값 %d", c.body, postResp.StatusCode, c.want)
		}
	}
}

func TestMonitorSnapshotEndpointIsReadOnly(t *testing.T) {
	t.Setenv("A2A_AGENTS_FILE", filepath.Join(t.TempDir(), "agents.json"))
	t.Setenv("A2A_POOL_FILE", filepath.Join(t.TempDir(), "pool.json"))
	b := board.New(filepath.Join(t.TempDir(), "board.json"))
	if _, err := b.SendMessage("codex", "agy", "private prompt body", "delegate", ""); err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}
	d := &dispatch.Dispatcher{Board: b, Pool: acp.NewSessionPool(nil), DefaultCwd: t.TempDir()}
	srv := httptest.NewServer(NewMux(d))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/monitor/snapshot")
	if err != nil {
		t.Fatalf("GET /monitor/snapshot failed: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", resp.StatusCode, http.StatusOK, raw)
	}
	if strings.Contains(string(raw), "private prompt body") {
		t.Fatalf("snapshot leaked message body: %s", raw)
	}
	var got struct {
		Pool   board.PoolStatus `json:"pool"`
		Agents []struct {
			ID string `json:"id"`
		} `json:"agents"`
		Tasks []struct {
			TaskID string `json:"task_id"`
		} `json:"tasks"`
		Sessions []json.RawMessage `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if len(got.Pool.Families) != 3 || len(got.Agents) != 3 || len(got.Tasks) != 1 || got.Tasks[0].TaskID == "" || got.Sessions == nil {
		t.Fatalf("snapshot = %s", raw)
	}
}

func TestMonitorSnapshotDoesNotLeakBoardErrors(t *testing.T) {
	dir := t.TempDir()
	boardPath := filepath.Join(dir, "broken-board.json")
	if err := os.WriteFile(boardPath, []byte("not json"), 0o600); err != nil {
		t.Fatalf("write broken board: %v", err)
	}
	b := board.New(boardPath)
	d := &dispatch.Dispatcher{Board: b, Pool: acp.NewSessionPool(nil), DefaultCwd: t.TempDir()}
	srv := httptest.NewServer(NewMux(d))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/monitor/snapshot")
	if err != nil {
		t.Fatalf("GET /monitor/snapshot failed: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d: %s", resp.StatusCode, http.StatusInternalServerError, raw)
	}
	if !strings.Contains(string(raw), `"error":"snapshot unavailable"`) || strings.Contains(string(raw), boardPath) {
		t.Fatalf("error response leaked board path: %s", raw)
	}
}

func TestMonitorSnapshotCacheCoalescesPolling(t *testing.T) {
	b := board.New(filepath.Join(t.TempDir(), "board.json"))
	d := &dispatch.Dispatcher{Board: b, Pool: acp.NewSessionPool(nil), DefaultCwd: t.TempDir()}
	srv := httptest.NewServer(NewMux(d))
	defer srv.Close()

	first, err := http.Get(srv.URL + "/monitor/snapshot")
	if err != nil {
		t.Fatalf("first snapshot: %v", err)
	}
	firstRaw, _ := io.ReadAll(first.Body)
	first.Body.Close()
	if _, err := b.SendMessage("codex", "agy", "new work", "delegate", ""); err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}
	second, err := http.Get(srv.URL + "/monitor/snapshot")
	if err != nil {
		t.Fatalf("second snapshot: %v", err)
	}
	secondRaw, _ := io.ReadAll(second.Body)
	second.Body.Close()
	if !bytes.Equal(firstRaw, secondRaw) {
		t.Fatalf("cache returned different snapshots within TTL:\nfirst=%s\nsecond=%s", firstRaw, secondRaw)
	}
}

func TestAgentRoleHTTPRequiresOperatorForWrites(t *testing.T) {
	t.Setenv("A2A_PRIVILEGED_WRITE_TOKEN", "test-role-key")
	store := board.New(filepath.Join(t.TempDir(), "board.json"))
	mux := NewMux(&dispatch.Dispatcher{Board: store, PoolActor: "user"})
	const body = `{"jsonrpc":"2.0","id":1,"method":"a2a/role","params":{"action":"set","agent":"codex","role":"Review","from_agent":"user"}}`
	for _, tc := range []struct {
		bearer string
		want   int
	}{{"", http.StatusForbidden}, {"Bearer test-role-key", http.StatusOK}} {
		req := httptest.NewRequest(http.MethodPost, "/a2a", strings.NewReader(body))
		req.Header.Set("Authorization", tc.bearer)
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, req)
		if resp.Code != tc.want {
			t.Fatalf("HTTP status = %v, want %v, response = %s", resp.Code, tc.want, resp.Body)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/monitor/snapshot", nil)
	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `"role":"Review"`) {
		t.Fatalf("snapshot status = %d, response = %s", resp.Code, resp.Body)
	}
}

func TestTaskWorktreeHTTPAuthAndPathVisibility(t *testing.T) {
	t.Setenv("A2A_PRIVILEGED_WRITE_TOKEN", "test-worktree-key")
	store := board.New(filepath.Join(t.TempDir(), "board.json"))
	task, err := store.UpsertTask("user", "codex", "example", "working", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetTaskWorktree(task.TaskID, board.TaskWorktree{BaseCommit: "test-commit", Path: "/private/task-checkout"}); err != nil {
		t.Fatal(err)
	}
	mux := NewMux(&dispatch.Dispatcher{Board: store})
	for _, tc := range []struct {
		path, body, bearer string
		want               int
		showPath           bool
	}{
		{"/a2a", `{"method":"a2a/codex","params":{"prompt":"test","worktree_base":"HEAD"}}`, "", http.StatusForbidden, false},
		{"/a2a", `{"method":"tasks/get","params":{"task_id":"` + task.TaskID + `"}}`, "", http.StatusOK, false},
		{"/a2a", `{"method":"tasks/get","params":{"task_id":"` + task.TaskID + `"}}`, "Bearer test-worktree-key", http.StatusOK, true},
		{"/agents", "", "", http.StatusOK, false},
		{"/monitor/snapshot", "", "", http.StatusOK, false},
	} {
		method := http.MethodPost
		if tc.body == "" {
			method = http.MethodGet
		}
		req := httptest.NewRequest(method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", tc.bearer)
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, req)
		body := resp.Body.String()
		if resp.Code != tc.want || strings.Contains(body, "/private/task-checkout") != tc.showPath ||
			(tc.want == http.StatusOK && !strings.Contains(body, "test-commit")) {
			t.Errorf("%s status = %d, response = %s", tc.path, resp.Code, body)
		}
	}
}
