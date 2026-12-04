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

	"github.com/LeeYudok/dok3orchestrator/internal/acp"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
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

func TestQueueHTTPEndpointAndMonitorExposure(t *testing.T) {
	jobsPath := filepath.Join(t.TempDir(), "jobs.json")
	if err := os.WriteFile(jobsPath, []byte(`{"prompt_contract":"off","require_evidence":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_JOBS_FILE", jobsPath)
	t.Setenv("A2A_AGENTS_FILE", filepath.Join(t.TempDir(), "agents.json"))
	t.Setenv("A2A_POOL_FILE", filepath.Join(t.TempDir(), "pool.json"))

	d := &dispatch.Dispatcher{
		Board:      board.New(filepath.Join(t.TempDir(), "board.json")),
		DefaultCwd: "/private/queue-repo",
	}
	mux := NewMux(d)

	// Enqueue unapproved task over HTTP; unprivileged response hides cwd
	req := httptest.NewRequest(http.MethodPost, "/a2a", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"a2a/queue","params":{"action":"enqueue","prompt":"secret queue prompt","approved":false,"priority":3,"scope":"http-scope"}}`))
	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("enqueue status = %d, body = %s", resp.Code, resp.Body)
	}
	if strings.Contains(resp.Body.String(), "/private/queue-repo") {
		t.Fatalf("unprivileged queue response leaked cwd: %s", resp.Body)
	}

	// Monitor snapshot exposes scheduler awaiting_approval without leaking prompt or cwd
	mreq := httptest.NewRequest(http.MethodGet, "/monitor/snapshot", nil)
	mresp := httptest.NewRecorder()
	mux.ServeHTTP(mresp, mreq)
	body := mresp.Body.String()
	if mresp.Code != http.StatusOK || !strings.Contains(body, `"awaiting_approval"`) {
		t.Fatalf("monitor snapshot status = %d, body = %s", mresp.Code, body)
	}
	if strings.Contains(body, "secret queue prompt") || strings.Contains(body, "/private/queue-repo") {
		t.Fatalf("monitor snapshot leaked prompt or cwd: %s", body)
	}

	// Unprivileged HTTP approve/approved enqueue is forbidden
	for _, payload := range []string{
		`{"jsonrpc":"2.0","id":2,"method":"a2a/queue","params":{"action":"approve","task_id":"task-x"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"a2a/queue","params":{"action":"enqueue","prompt":"p","approved":true}}`,
	} {
		areq := httptest.NewRequest(http.MethodPost, "/a2a", strings.NewReader(payload))
		aresp := httptest.NewRecorder()
		mux.ServeHTTP(aresp, areq)
		if aresp.Code != http.StatusForbidden {
			t.Fatalf("unprivileged %s status = %d, want 403", payload, aresp.Code)
		}
	}
}

func TestDaemonRoutesAgentDelegationGroupAndStatusMine(t *testing.T) {
	t.Setenv("A2A_PRIVILEGED_WRITE_TOKEN", "op-key")
	t.Setenv("A2A_JOBS_FILE", filepath.Join(t.TempDir(), "jobs.json"))
	agentsPath := filepath.Join(t.TempDir(), "agents.json")
	if err := os.WriteFile(agentsPath, []byte(`[{"id":"echoer","executor":{"type":"command","command":["sh","-c","cat >/dev/null; echo ok"],"prompt_mode":"stdin"}}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_AGENTS_FILE", agentsPath)
	store := board.New(filepath.Join(t.TempDir(), "board.json"))
	mux := NewMux(&dispatch.Dispatcher{Board: store, DefaultCwd: t.TempDir()})

	// 1. a2a_delegate_to_agent works via HTTP
	req := httptest.NewRequest(http.MethodPost, "/a2a", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"a2a_delegate_to_agent","params":{"agent_id":"echoer","from_agent":"claude","prompt":"목표: 테스트\n근거 자료: a.go\n범위: 확인\n금지 구역: 없음\n검증: true\n보고 형식: EVIDENCE/UNVERIFIED"}}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"task_id"`) {
		t.Fatalf("a2a_delegate_to_agent status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. a2a_task_status with mine=true returns summary for claude
	req = httptest.NewRequest(http.MethodPost, "/a2a", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"a2a_task_status","params":{"mine":true,"from_agent":"claude"}}`))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"completed":1`) {
		t.Fatalf("a2a_task_status mine status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 3. a2a_delegate_group requires operator auth (403 without token)
	req = httptest.NewRequest(http.MethodPost, "/a2a", strings.NewReader(`{"jsonrpc":"2.0","id":3,"method":"a2a_delegate_group","params":{"agents":["echoer","echoer"],"prompt":"x"}}`))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a2a_delegate_group without auth = %d, want 403 (%s)", rec.Code, rec.Body.String())
	}
}

func TestCoordinatorAssignAndSuccessionHTTPAuth(t *testing.T) {
	dir := t.TempDir()
	agentsPath := filepath.Join(dir, "agents.json")
	if err := os.WriteFile(agentsPath, []byte(`[{"id":"agy","availability":"available","coordinator_capable":true},{"id":"codex","availability":"available","coordinator_capable":true}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_AGENTS_FILE", agentsPath)
	t.Setenv("A2A_JOBS_FILE", filepath.Join(dir, "jobs.json"))
	t.Setenv("A2A_PRIVILEGED_WRITE_TOKEN", "test-coord-op-key")

	store := board.New(filepath.Join(dir, "board.json"))
	mux := NewMux(&dispatch.Dispatcher{Board: store, PoolActor: "user"})

	cases := []struct {
		name   string
		body   string
		bearer string
		want   int
	}{
		{"토큰 없는 assign 거절", `{"jsonrpc":"2.0","id":1,"method":"a2a/coord","params":{"action":"assign","to_agent":"agy","reason":"지휘자는 너야"}}`, "", http.StatusForbidden},
		{"운영자 토큰 assign 허용", `{"jsonrpc":"2.0","id":2,"method":"a2a/coord","params":{"action":"assign","to_agent":"agy","reason":"지휘자는 너야"}}`, "Bearer test-coord-op-key", http.StatusOK},
		{"토큰 없는 set_succession 거절", `{"jsonrpc":"2.0","id":3,"method":"a2a/coord","params":{"action":"set_succession","succession":["agy","codex"]}}`, "", http.StatusForbidden},
		{"운영자 토큰 set_succession 허용", `{"jsonrpc":"2.0","id":4,"method":"a2a/coord","params":{"action":"set_succession","succession":["agy","codex"]}}`, "Bearer test-coord-op-key", http.StatusOK},
		{"비지휘자 force claim 거절", `{"jsonrpc":"2.0","id":5,"method":"a2a/coord","params":{"action":"claim","agent_id":"codex","expected_term":1,"force":true,"reason":"탈취"}}`, "", http.StatusForbidden},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodPost, "/a2a", strings.NewReader(tc.body))
		req.Header.Set("Authorization", tc.bearer)
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, req)
		if resp.Code != tc.want {
			t.Errorf("%s: status = %d, want %d, body = %s", tc.name, resp.Code, tc.want, resp.Body)
		}
	}
	lease, err := store.GetCoordinator()
	if err != nil || lease == nil || lease.Leader != "agy" || lease.AssignedBy != "user" || lease.Reason != "지휘자는 너야" {
		t.Fatalf("저장된 리스 불일치: %+v, err=%v", lease, err)
	}
}
