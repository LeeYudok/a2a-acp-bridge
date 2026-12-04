package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
	"github.com/LeeYudok/dok3orchestrator/internal/jsonrpc"
)

func TestMCPThinClientForwardsDelegationStatusAndCancelToDaemon(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "serve-a2a.token")
	if err := os.WriteFile(tokenFile, []byte("daemon-secret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_PRIVILEGED_WRITE_TOKEN", "")
	t.Setenv("A2A_SERVER_TOKEN", "")
	t.Setenv("A2A_SERVER_TOKEN_FILE", tokenFile)

	var (
		mu       sync.Mutex
		recorded []struct {
			auth   string
			method string
			params map[string]any
		}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req jsonrpc.Request
		dec := json.NewDecoder(r.Body)
		dec.UseNumber()
		if err := dec.Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		recorded = append(recorded, struct {
			auth   string
			method string
			params map[string]any
		}{auth: r.Header.Get("Authorization"), method: req.Method, params: req.Params})
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if req.Method == "a2a_delegate_to_agent" && req.Params["prompt"] == "forbidden" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":"task worktrees require operator authentication"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  map[string]any{"proxied": true, "method": req.Method, "task_id": "task-daemon-1"},
		})
	}))
	defer srv.Close()
	t.Setenv("A2A_SERVER_URL", srv.URL)

	workDir := t.TempDir()
	d := &dispatch.Dispatcher{
		Board:      board.New(filepath.Join(t.TempDir(), "board.json")),
		DefaultCwd: workDir,
		Caller:     "claude",
	}

	// 1. Delegation forwards with Bearer token, from_agent, and cwd
	resp := Handle(context.Background(), d, jsonrpc.Request{
		JSONRPC: "2.0",
		ID:      1,
		Method:  "tools/call",
		Params: map[string]any{
			"name":      "a2a_delegate_to_agent",
			"arguments": map[string]any{"agent_id": "codex", "prompt": "do work", "async": true},
		},
	})
	resMap := resp["result"].(map[string]any)
	if isErr, _ := resMap["isError"].(bool); isErr {
		t.Fatalf("proxied delegation failed: %+v", resMap)
	}
	text := resMap["content"].([]map[string]any)[0]["text"].(string)
	if !strings.Contains(text, `"proxied": true`) || !strings.Contains(text, "task-daemon-1") {
		t.Fatalf("unexpected proxied response: %s", text)
	}

	// 2. Status (mine) and Cancel forward to daemon
	for i, args := range []map[string]any{
		{"mine": true},
		{"task_id": "task-daemon-1", "state": "canceled"},
	} {
		r := Handle(context.Background(), d, jsonrpc.Request{
			JSONRPC: "2.0",
			ID:      i + 2,
			Method:  "tools/call",
			Params:  map[string]any{"name": "a2a_task_status", "arguments": args},
		})
		if isErr, _ := r["result"].(map[string]any)["isError"].(bool); isErr {
			t.Fatalf("proxied status/cancel failed: %+v", r)
		}
	}

	// 3. Explicit 403 error from daemon does NOT fall back to local execution
	errResp := Handle(context.Background(), d, jsonrpc.Request{
		JSONRPC: "2.0",
		ID:      4,
		Method:  "tools/call",
		Params: map[string]any{
			"name":      "a2a_delegate_to_agent",
			"arguments": map[string]any{"agent_id": "codex", "prompt": "forbidden"},
		},
	})
	if isErr, _ := errResp["result"].(map[string]any)["isError"].(bool); !isErr {
		t.Fatalf("daemon 403 must return isError=true without local fallback: %+v", errResp)
	}

	// 4. Board messaging stays local (does not hit daemon)
	msgResp := Handle(context.Background(), d, jsonrpc.Request{
		JSONRPC: "2.0",
		ID:      5,
		Method:  "tools/call",
		Params: map[string]any{
			"name":      "a2a_send_message",
			"arguments": map[string]any{"to_agent": "codex", "intent": "sync", "content": "ping"},
		},
	})
	if isErr, _ := msgResp["result"].(map[string]any)["isError"].(bool); isErr {
		t.Fatalf("local send_message failed: %+v", msgResp)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(recorded) != 4 {
		t.Fatalf("daemon calls = %d, want 4", len(recorded))
	}
	if recorded[0].auth != "Bearer daemon-secret-token" {
		t.Fatalf("Authorization = %q, want Bearer daemon-secret-token", recorded[0].auth)
	}
	if recorded[0].params["from_agent"] != "claude" || recorded[0].params["cwd"] != workDir {
		t.Fatalf("forwarded params = %+v, want from_agent=claude cwd=%s", recorded[0].params, workDir)
	}
	if recorded[1].params["from_agent"] != "claude" {
		t.Fatalf("status mine params = %+v, want from_agent=claude", recorded[1].params)
	}
}

func TestMCPThinClientFallsBackLocallyWhenDaemonUnreachable(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := ln.Addr().String()
	_ = ln.Close()

	t.Setenv("A2A_SERVER_URL", "http://"+closedAddr)
	t.Setenv("A2A_SERVER_TOKEN", "")
	t.Setenv("A2A_SERVER_TOKEN_FILE", "")
	t.Setenv("A2A_PRIVILEGED_WRITE_TOKEN", "")

	var warnBuf bytes.Buffer
	prevOut := remoteWarningOut
	remoteWarningOut = &warnBuf
	t.Cleanup(func() { remoteWarningOut = prevOut })

	b := board.New(filepath.Join(t.TempDir(), "board.json"))
	if _, err := b.UpsertTask("claude", "codex", "local task", "working", "task-local-1", ""); err != nil {
		t.Fatal(err)
	}
	d := &dispatch.Dispatcher{Board: b, Caller: "claude", DefaultCwd: t.TempDir()}

	resp := Handle(context.Background(), d, jsonrpc.Request{
		JSONRPC: "2.0",
		ID:      1,
		Method:  "tools/call",
		Params: map[string]any{
			"name":      "a2a_task_status",
			"arguments": map[string]any{"mine": true},
		},
	})
	resMap := resp["result"].(map[string]any)
	if isErr, _ := resMap["isError"].(bool); isErr {
		t.Fatalf("fallback to local failed: %+v", resMap)
	}
	text := resMap["content"].([]map[string]any)[0]["text"].(string)
	if !strings.Contains(text, "task-local-1") || !strings.Contains(text, "daemon_warning") {
		t.Fatalf("expected local task and daemon_warning in response: %s", text)
	}
	if !strings.Contains(warnBuf.String(), "상시 데몬") {
		t.Fatalf("expected stderr warning when daemon unreachable, got: %q", warnBuf.String())
	}
}
