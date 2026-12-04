package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3orchestrator/internal/acp"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
	"github.com/LeeYudok/dok3orchestrator/internal/jsonrpc"
)

func TestServeHandlesInitializeAndToolsList(t *testing.T) {
	d := &dispatch.Dispatcher{Board: board.New(filepath.Join(t.TempDir(), "board.json")), Pool: acp.NewSessionPool(nil), DefaultCwd: t.TempDir()}
	in := strings.NewReader(strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"codex-mcp-client"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"no_such_tool"}}`,
	}, "\n") + "\n")
	var out bytes.Buffer
	if err := Serve(context.Background(), d, in, &out); err != nil {
		t.Fatalf("Serve 실패: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if got, want := len(lines), 3; got != want {
		t.Fatalf("MCP 출력 줄 수 = %d, 원하는 값 %d (알림에는 응답하지 않아야 함)", got, want)
	}
	if d.Caller != "codex" {
		t.Fatalf("initialize clientInfo 로 Caller 를 정해야 함: %q", d.Caller)
	}
	var last struct {
		Result struct {
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[2]), &last); err != nil || !last.Result.IsError {
		t.Fatalf("없는 도구 호출은 isError=true 여야 함: %s", lines[2])
	}
}

func TestCoordinatorMutationRequiresHostIdentity(t *testing.T) {
	agentsPath := filepath.Join(t.TempDir(), "agents.json")
	if err := os.WriteFile(agentsPath, []byte(`[{"id":"claude","availability":"available","coordinator_capable":true,"executor":{"type":"claude","command":["claude"]}}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_AGENTS_FILE", agentsPath)
	t.Setenv("A2A_JOBS_FILE", filepath.Join(t.TempDir(), "jobs.json"))

	b := board.New(filepath.Join(t.TempDir(), "board.json"))
	if _, err := b.SetApprovedSuccession("user", []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	d := &dispatch.Dispatcher{Board: b, Caller: "claude"}
	params := map[string]any{
		"name":      "a2a_coordinator_lease",
		"arguments": map[string]any{"action": "claim", "agent_id": "claude", "expected_term": 0},
	}
	ctx := context.Background()
	callTool(ctx, d, 1, params)
	if lease, err := d.Board.GetCoordinator(); err != nil || lease != nil {
		t.Fatalf("unverified caller mutated lease: %+v, %v", lease, err)
	}
	d.PoolActor = "codex"
	callTool(ctx, d, 2, params)
	if lease, err := d.Board.GetCoordinator(); err != nil || lease != nil {
		t.Fatalf("different host identity mutated lease: %+v, %v", lease, err)
	}
	d.PoolActor = "claude"
	callTool(ctx, d, 3, params)
	if lease, err := d.Board.GetCoordinator(); err != nil || lease == nil || lease.Leader != "claude" {
		t.Fatalf("host-verified mutation failed: %+v, %v", lease, err)
	}
	// MCP 에이전트는 운영자 전용 assign 을 호출할 수 없다(#105)
	assignResp := callTool(ctx, d, 4, map[string]any{
		"name":      "a2a_coordinator_lease",
		"arguments": map[string]any{"action": "assign", "to_agent": "claude", "reason": "self assign"},
	})
	if isErr, _ := assignResp["result"].(map[string]any)["isError"].(bool); !isErr {
		t.Fatalf("MCP 에이전트의 assign 은 거절돼야 함: %+v", assignResp)
	}
}

func TestMCPSendMessageCancellationAndRequestReplay(t *testing.T) {
	t.Setenv("A2A_JOBS_FILE", filepath.Join(t.TempDir(), "jobs.json"))
	d := &dispatch.Dispatcher{Board: board.New(filepath.Join(t.TempDir(), "board.json")), PoolActor: "codex"}
	q, err := d.Board.SendMessage("claude", "codex", "질문", "chat", "")
	if err != nil {
		t.Fatal(err)
	}
	req := jsonrpc.Request{
		JSONRPC: "2.0",
		ID:      7,
		Method:  "tools/call",
		Params: map[string]any{
			"name": "a2a_send_message",
			"arguments": map[string]any{
				"reply_to": q.MessageID,
				"content":  "EVIDENCE: internal/mcp/server.go:84\nUNVERIFIED: 없음",
			},
		},
	}
	ctx := board.WithMessageRequestKey(context.Background(), "mcp-session:7")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	canceledResp := Handle(canceled, d, req)
	if isErr, _ := canceledResp["result"].(map[string]any)["isError"].(bool); !isErr {
		t.Fatalf("canceled MCP send must fail: %+v", canceledResp)
	}
	firstResp := Handle(ctx, d, req)
	secondResp := Handle(ctx, d, req)
	parseMsg := func(resp map[string]any) board.Message {
		t.Helper()
		res := resp["result"].(map[string]any)
		if isErr, _ := res["isError"].(bool); isErr {
			t.Fatalf("unexpected MCP error: %+v", res)
		}
		text := res["content"].([]map[string]any)[0]["text"].(string)
		var msg board.Message
		if err := json.Unmarshal([]byte(text), &msg); err != nil {
			t.Fatalf("unmarshal MCP message: %v (%s)", err, text)
		}
		return msg
	}
	first := parseMsg(firstResp)
	second := parseMsg(secondResp)
	if first.Intent != "reply" || first.MessageID != second.MessageID {
		t.Fatalf("MCP replay mismatch: first=%+v second=%+v", first, second)
	}
	inbox, err := d.Board.ReceiveInbox("claude", false, false, 20, false)
	if err != nil || inbox.Total != 1 {
		t.Fatalf("inbox = %+v, %v; want one reply", inbox, err)
	}
}
