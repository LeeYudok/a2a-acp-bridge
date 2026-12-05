package a2a

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
	"github.com/LeeYudok/dok3orchestrator/internal/identity"
)

// privateTempDir 는 umask 와 무관하게 소유자 전용(0700) 임시 디렉터리를 만든다.
// testing.T.TempDir 의 하위 디렉터리는 os.Mkdir(0o777) 로 만들어져 umask 0022 에서 0755 가 되고,
// 엄격 모드의 보드 저장소 권한 검사(CheckPrivatePermissions)가 이를 거절한다.
func privateTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("chmod temp dir: %v", err)
	}
	return dir
}

func TestStrictHTTPAuthenticatesIndividualSessions(t *testing.T) {
	token := strings.Repeat("a", 32)
	expired := strings.Repeat("b", 32)
	legacy := strings.Repeat("c", 32)
	dir := privateTempDir(t)
	path := filepath.Join(dir, "creds.json")
	now := time.Now()
	writeCredentials(t, path,
		testCredential("codex", "one", identity.RoleAgent, token, now.Add(time.Hour), false),
		testCredential("codex", "two", identity.RoleAgent, expired, now.Add(-time.Hour), false),
	)
	t.Setenv(agentCredentialsFileEnv, path)
	t.Setenv("A2A_PRIVILEGED_WRITE_TOKEN", legacy)
	t.Setenv("A2A_POOL_WRITE_TOKEN", legacy)
	t.Setenv("A2A_SERVER_TOKEN", legacy)
	b := board.New(filepath.Join(dir, "board.json"))
	handler, err := serverHandler(&dispatch.Dispatcher{Board: b}, "127.0.0.1:0", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := identity.FromContext(r.Context())
		want := identity.Principal{AgentID: "codex", SessionID: "one", Role: identity.RoleAgent}
		if !ok || principal != want {
			t.Errorf("authenticated identity = %+v (%t), want %+v", principal, ok, want)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name    string
		headers []string
		status  int
	}{
		{"session", []string{"bearer " + token}, http.StatusNoContent},
		{"missing", nil, http.StatusUnauthorized},
		{"expired", []string{"Bearer " + expired}, http.StatusUnauthorized},
		{"legacy", []string{"Bearer " + legacy}, http.StatusUnauthorized},
		{"duplicate", []string{"Bearer " + token, "Bearer " + token}, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/agents", nil)
			request.Header["Authorization"] = tc.headers
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != tc.status {
				t.Fatalf("status = %d, want %d", response.Code, tc.status)
			}
			if tc.status == http.StatusUnauthorized && response.Header().Get("WWW-Authenticate") == "" {
				t.Fatal("missing WWW-Authenticate challenge")
			}
		})
	}
	entries, err := b.ReadAudit(50)
	if err != nil || len(entries) < 4 {
		t.Fatalf("expected auth.denied audit entries, got %+v, %v", entries, err)
	}
	for _, e := range entries {
		if strings.Contains(e.Reason, expired) || strings.Contains(e.Reason, legacy) || strings.Contains(e.Reason, token) {
			t.Fatalf("token leaked into audit log: %+v", e)
		}
	}
	health := httptest.NewRecorder()
	handler.ServeHTTP(health, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if health.Code != http.StatusOK || health.Body.String() != "ok" {
		t.Fatalf("healthz = %d %q, want 200 ok", health.Code, health.Body.String())
	}
}

func TestStrictHTTPReadsAtomicCredentialChanges(t *testing.T) {
	previous := strings.Repeat("a", 32)
	current := strings.Repeat("b", 32)
	path := filepath.Join(t.TempDir(), "creds.json")
	expires := time.Now().Add(time.Hour)
	writeCredentials(t, path, testCredential("codex", "one", identity.RoleAgent, previous, expires, false))
	t.Setenv(agentCredentialsFileEnv, path)
	handler, err := serverHandler(nil, "[::1]:0", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	if err != nil {
		t.Fatal(err)
	}
	requireStatus(t, handler, http.MethodGet, "/agents", "", previous, http.StatusNoContent)
	update := path + ".next"
	writeCredentials(t, update,
		testCredential("codex", "one", identity.RoleAgent, previous, expires, true),
		testCredential("codex", "two", identity.RoleAgent, current, expires, false),
	)
	if err := os.Rename(update, path); err != nil {
		t.Fatal(err)
	}
	requireStatus(t, handler, http.MethodGet, "/agents", "", previous, http.StatusUnauthorized)
	requireStatus(t, handler, http.MethodGet, "/agents", "", current, http.StatusNoContent)
	if err := os.WriteFile(path, []byte("invalid"), 0o600); err != nil {
		t.Fatal(err)
	}
	requireStatus(t, handler, http.MethodGet, "/agents", "", current, http.StatusServiceUnavailable)
}

func TestStrictHTTPRequiresAuthenticatedAdminForOperatorRoutes(t *testing.T) {
	agent := strings.Repeat("a", 32)
	admin := strings.Repeat("b", 32)
	dir := privateTempDir(t)
	path := filepath.Join(dir, "creds.json")
	expires := time.Now().Add(time.Hour)
	writeCredentials(t, path,
		testCredential("codex", "worker", identity.RoleAgent, agent, expires, false),
		testCredential("user", "operator", identity.RoleAdmin, admin, expires, false),
	)
	t.Setenv(agentCredentialsFileEnv, path)
	t.Setenv("A2A_PRIVILEGED_WRITE_TOKEN", agent)
	t.Setenv("A2A_POOL_WRITE_TOKEN", agent)
	t.Setenv("A2A_AGENTS_FILE", filepath.Join(dir, "agents.json"))
	t.Setenv("A2A_POOL_FILE", filepath.Join(dir, "pool.json"))
	b := board.New(filepath.Join(dir, "board.json"))
	d := &dispatch.Dispatcher{Board: b, PoolActor: "user"}
	handler, err := serverHandler(d, "127.0.0.1:0", NewMux(d))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/agents", ""},
		{http.MethodGet, "/monitor/snapshot", ""},
		{http.MethodPost, "/a2a", `{"method":"a2a/pool","params":{"action":"set","max_total":3}}`},
		{http.MethodPost, "/a2a", `{"method":"a2a/role","params":{"action":"set","agent":"codex","role":"Review"}}`},
	} {
		requireStatus(t, handler, tc.method, tc.path, tc.body, agent, http.StatusForbidden)
		requireStatus(t, handler, tc.method, tc.path, tc.body, admin, http.StatusOK)
	}
}

func TestStrictHTTPRejectsFIFOWithoutBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.fifo")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAgentCredentials(path); err == nil {
		t.Fatal("expected FIFO credentials path to be rejected")
	}
}

func TestStrictHTTPAttributesMessageScopesReadsAndCoordHandoff(t *testing.T) {
	codexTok := strings.Repeat("a", 32)
	agyTok := strings.Repeat("b", 32)
	adminTok := strings.Repeat("c", 32)
	dir := privateTempDir(t)
	path := filepath.Join(dir, "credentials.json")
	exp := time.Now().Add(time.Hour)
	writeCredentials(t, path,
		testCredential("codex", "worker", identity.RoleAgent, codexTok, exp, false),
		testCredential("agy", "worker", identity.RoleAgent, agyTok, exp, false),
		testCredential("user", "op", identity.RoleAdmin, adminTok, exp, false),
	)
	agentsPath := filepath.Join(dir, "agents.json")
	if err := os.WriteFile(agentsPath, []byte(`[
		{"id":"codex","name":"Codex","availability":"available","coordinator_capable":true},
		{"id":"agy","name":"AGY","availability":"available","coordinator_capable":true}
	]`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(agentCredentialsFileEnv, path)
	t.Setenv("A2A_AGENTS_FILE", agentsPath)
	b := board.New(filepath.Join(dir, "board.json"))
	other, err := b.SendMessage("agy", "claude", "private task", "delegate", "")
	if err != nil {
		t.Fatal(err)
	}
	d := &dispatch.Dispatcher{Board: b, Caller: "user"}
	handler, err := serverHandler(d, "127.0.0.1:0", NewMux(d))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	call := func(tok, body string, want int) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, server.URL+"/a2a", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("status = %d, want %d for %s", res.StatusCode, want, body)
		}
	}
	call(codexTok, `{"method":"tasks/send","params":{"to_agent":"claude","content":"authored message"}}`, http.StatusOK)
	call(codexTok, `{"method":"tasks/send","params":{"to_agent":"claude","from_agent":"user","content":"spoofed message"}}`, http.StatusForbidden)
	call(codexTok, fmt.Sprintf(`{"method":"tasks/get","params":{"task_id":%q}}`, other.TaskID), http.StatusForbidden)
	call(codexTok, `{"method":"tasks/receive","params":{"agent_id":"agy"}}`, http.StatusForbidden)
	call(codexTok, `{"method":"tasks/receive","params":{}}`, http.StatusOK)

	// Coordinator auth over HTTP: agent cannot claim; admin assigns; codex proposes handoff; agy accepts.
	call(codexTok, `{"method":"a2a/coord","params":{"action":"claim","expected_term":0}}`, http.StatusForbidden)
	call(adminTok, `{"method":"a2a/coord","params":{"action":"assign","to_agent":"codex","reason":"init"}}`, http.StatusOK)
	call(codexTok, `{"method":"a2a/coord","params":{"action":"handoff","to_agent":"agy","expected_term":1}}`, http.StatusOK)
	call(agyTok, `{"method":"a2a/coord","params":{"action":"accept","expected_term":0}}`, http.StatusConflict)
	call(agyTok, `{"method":"a2a/coord","params":{"action":"accept","expected_term":1}}`, http.StatusOK)
	call(agyTok, `{"method":"a2a/coord","params":{"action":"accept","expected_term":1}}`, http.StatusConflict)

	inbox, err := b.ReceiveInbox("claude", false, false, 20, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range inbox.Messages {
		if message.Content == "authored message" && message.FromAgent == "codex" {
			call(codexTok, fmt.Sprintf(`{"method":"tasks/get","params":{"task_id":%q}}`, message.TaskID), http.StatusOK)
			return
		}
	}
	t.Fatal("board did not attribute the message to the authenticated agent")
}

func TestStrictHTTPRejectsInvalidStartupConfiguration(t *testing.T) {
	dir := t.TempDir()
	valid := filepath.Join(dir, "creds.json")
	writeCredentials(t, valid)
	permissive := filepath.Join(dir, "permissive.json")
	writeCredentials(t, permissive)
	if err := os.Chmod(permissive, 0o644); err != nil {
		t.Fatal(err)
	}
	oversized := filepath.Join(dir, "oversized.json")
	if err := os.WriteFile(oversized, []byte(strings.Repeat(" ", maxAgentCredentialsSize+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	badBoardPath := filepath.Join(dir, "bad_board.json")
	if err := os.WriteFile(badBoardPath, []byte(`{}`), 0o600); err != nil || os.Chmod(badBoardPath, 0o644) != nil {
		t.Fatalf("prepare bad board: %v", err)
	}
	t.Run("permissive board storage", func(t *testing.T) {
		t.Setenv(agentCredentialsFileEnv, valid)
		if h, err := serverHandler(&dispatch.Dispatcher{Board: board.New(badBoardPath)}, "127.0.0.1:0", http.NotFoundHandler()); err == nil || h != nil {
			t.Fatal("expected permissive board storage to prevent serving")
		}
	})
	for _, tc := range []struct{ name, addr, path string }{
		{"empty path", "127.0.0.1:0", ""},
		{"missing file", "127.0.0.1:0", filepath.Join(dir, "missing.json")},
		{"directory", "127.0.0.1:0", dir},
		{"permissive permissions", "127.0.0.1:0", permissive},
		{"oversized file", "127.0.0.1:0", oversized},
		{"non-loopback", "0.0.0.0:0", valid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(agentCredentialsFileEnv, tc.path)
			t.Setenv("A2A_SERVER_TOKEN", "legacy")
			if h, err := serverHandler(nil, tc.addr, http.NotFoundHandler()); err == nil || h != nil {
				t.Fatal("expected invalid strict configuration to prevent serving")
			}
		})
	}
}

func testCredential(agent, session string, role identity.Role, token string, expiry time.Time, revoked bool) map[string]any {
	return map[string]any{
		"agent_id": agent, "session_id": session, "role": role,
		"token_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(token))),
		"expires_at":   expiry.Format(time.RFC3339Nano), "revoked": revoked,
	}
}

func writeCredentials(t *testing.T, path string, entries ...map[string]any) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"credentials": append([]map[string]any{}, entries...)})
	if err != nil || os.WriteFile(path, raw, 0o600) != nil {
		t.Fatalf("writeCredentials(%s): %v", path, err)
	}
}

func requireStatus(t *testing.T, handler http.Handler, method, path, body, token string, want int) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != want {
		t.Errorf("%s %s (%s): status = %d, want %d (%s)", method, path, body, rec.Code, want, rec.Body)
	}
}
