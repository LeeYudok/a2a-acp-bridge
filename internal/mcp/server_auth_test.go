package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/acp"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

func TestServeBindsStrictIdentityInsteadOfClientName(t *testing.T) {
	token := strings.Repeat("a", 32)
	digest := sha256.Sum256([]byte(token))
	dir := t.TempDir()
	path := filepath.Join(dir, "credentials.json")
	registry := fmt.Sprintf(`{"credentials":[{"agent_id":"codex","session_id":"mcp-test","role":"agent","token_sha256":"%x","expires_at":"%s"}]}`,
		digest, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	if err := os.WriteFile(path, []byte(registry), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_AGENT_CREDENTIALS_FILE", path)
	t.Setenv("A2A_AGENT_TOKEN", token)
	t.Setenv("A2A_AGENT_ID", "user")
	t.Setenv("A2A_AGENTS_FILE", filepath.Join(dir, "agents.json"))
	d := &dispatch.Dispatcher{Board: board.New(filepath.Join(dir, "board.json")), Pool: acp.NewSessionPool(nil), DefaultCwd: dir}
	in := strings.NewReader(strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"user"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"a2a_send_message","arguments":{"from_agent":"user","to_agent":"agy","content":"spoof"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"a2a_send_message","arguments":{"to_agent":"agy","content":"authenticated"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"a2a_coordinator_lease","arguments":{"action":"claim","expected_term":0}}}`,
	}, "\n") + "\n")
	var out bytes.Buffer
	if err := Serve(context.Background(), d, in, &out); err != nil {
		t.Fatal(err)
	}
	if d.Caller == "user" {
		t.Fatal("MCP clientInfo.name elevated the authenticated caller")
	}
	byID := map[float64]map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var response map[string]any
		if err := json.Unmarshal([]byte(line), &response); err != nil {
			t.Fatal(err)
		}
		byID[response["id"].(float64)] = response
	}
	if len(byID) != 4 {
		t.Fatalf("responses = %d, want 4", len(byID))
	}
	if byID[2]["result"].(map[string]any)["isError"] != true {
		t.Fatalf("spoof response = %#v, want isError=true", byID[2])
	}
	if byID[4]["result"].(map[string]any)["isError"] != true {
		t.Fatalf("unauthorized claim response = %#v, want isError=true", byID[4])
	}
	inbox, err := d.Board.ReceiveInbox("agy", false, false, 10, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(inbox.Messages) != 1 || inbox.Messages[0].FromAgent != "codex" || inbox.Messages[0].Content != "authenticated" {
		t.Fatalf("inbox = %#v; want only authenticated codex message", inbox.Messages)
	}
}

type rotatingInput struct {
	first, second []byte
	rotate        func()
	read          int
}

func (r *rotatingInput) Read(p []byte) (int, error) {
	switch r.read {
	case 0:
		r.read++
		return copy(p, r.first), nil
	case 1:
		r.read++
		r.rotate()
		return copy(p, r.second), nil
	default:
		return 0, io.EOF
	}
}

func TestServeRevalidatesStrictCredentialsForEachRequest(t *testing.T) {
	token := strings.Repeat("b", 32)
	digest := sha256.Sum256([]byte(token))
	dir := t.TempDir()
	path := filepath.Join(dir, "credentials.json")
	write := func(revoked bool) {
		t.Helper()
		entry := map[string]any{
			"agent_id": "codex", "session_id": "mcp-test", "role": "agent",
			"token_sha256": fmt.Sprintf("%x", digest), "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			"revoked": revoked,
		}
		registry, err := json.Marshal(map[string]any{"credentials": []any{entry}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, registry, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(false)
	t.Setenv("A2A_AGENT_CREDENTIALS_FILE", path)
	t.Setenv("A2A_AGENT_TOKEN", token)
	d := &dispatch.Dispatcher{Board: board.New(filepath.Join(dir, "board.json")), Pool: acp.NewSessionPool(nil)}
	input := &rotatingInput{
		first:  []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize"}` + "\n"),
		second: []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"a2a_send_message","arguments":{"to_agent":"agy","content":"revoked"}}}` + "\n"),
		rotate: func() { write(true) },
	}
	var output bytes.Buffer
	if err := Serve(context.Background(), d, input, &output); err == nil || !strings.Contains(err.Error(), "invalid or expired") {
		t.Fatalf("Serve error = %v, want revoked credential failure", err)
	}
	inbox, err := d.Board.ReceiveInbox("agy", false, false, 10, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(inbox.Messages) != 0 {
		t.Fatalf("revoked request wrote messages: %#v", inbox.Messages)
	}
}
