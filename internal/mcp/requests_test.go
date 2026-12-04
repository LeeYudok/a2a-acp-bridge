package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
	"github.com/LeeYudok/dok3orchestrator/internal/jsonrpc"
)

type testResponses chan []byte

func (r testResponses) Write(p []byte) (int, error) {
	r <- append([]byte(nil), p...)
	return len(p), nil
}

func (r testResponses) requireID(t *testing.T, want any) {
	t.Helper()
	select {
	case data := <-r:
		var response struct{ ID any }
		if err := json.Unmarshal(data, &response); err != nil || response.ID != want {
			t.Fatalf("response = %s (%v), want ID %v", data, err, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("response with ID %v did not arrive", want)
	}
}

func writeRequest(t *testing.T, in io.Writer, request string) {
	t.Helper()
	if _, err := fmt.Fprintln(in, request); err != nil {
		t.Fatal(err)
	}
}

func startTestStream(t *testing.T, handle requestHandler) (*io.PipeWriter, testResponses, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	reader, input := io.Pipe()
	t.Cleanup(func() { _ = input.Close() })
	responses := make(testResponses, 8)
	done := make(chan error, 1)
	go func() { done <- serveRequests(ctx, reader, responses, handle) }()
	return input, responses, func() {
		t.Helper()
		_ = input.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("request stream did not stop")
		}
	}
}

func waitForRequest(t *testing.T, started <-chan struct{}) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("request did not start")
	}
}

const testSend = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"a2a_send_message","arguments":{"to_agent":"codex","content":"status update"}}}`

func TestMCPMessageDoesNotWaitForSlowTool(t *testing.T) {
	d := &dispatch.Dispatcher{Board: board.New(filepath.Join(t.TempDir(), "board.json"))}
	started := make(chan struct{})
	release := make(chan struct{})
	input, responses, finish := startTestStream(t, func(ctx context.Context, req jsonrpc.Request) map[string]any {
		if req.ID == "slow" {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return result(req.ID, map[string]any{})
		}
		return Handle(ctx, d, req)
	})
	writeRequest(t, input, `{"jsonrpc":"2.0","id":"slow","method":"tools/call"}`)
	waitForRequest(t, started)
	writeRequest(t, input, testSend)
	responses.requireID(t, float64(2))
	messages, err := d.Board.ReceiveInbox("codex", false, false, 20, false)
	if err != nil || messages.Total != 1 {
		t.Fatalf("inbox = %+v, err = %v; want one delivered message", messages, err)
	}
	close(release)
	responses.requireID(t, "slow")
	finish()
}

func TestMCPCancelledMessageIsNotWrittenOrReplayed(t *testing.T) {
	d := &dispatch.Dispatcher{Board: board.New(filepath.Join(t.TempDir(), "board.json"))}
	started := make(chan struct{})
	input, responses, finish := startTestStream(t, func(ctx context.Context, req jsonrpc.Request) map[string]any {
		if req.ID == json.Number("-0") {
			close(started)
			<-ctx.Done()
		}
		return Handle(ctx, d, req)
	})
	writeRequest(t, input, strings.Replace(testSend, `"id":2`, `"id":-0`, 1))
	waitForRequest(t, started)
	writeRequest(t, input, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":0}}`)
	writeRequest(t, input, strings.Replace(testSend, `"id":2`, `"id":0`, 1))
	writeRequest(t, input, `{"jsonrpc":"2.0","id":"0","method":"ping"}`)
	responses.requireID(t, "0")
	finish()
	if len(responses) != 0 {
		t.Fatal("cancelled request produced a response")
	}
	messages, err := d.Board.ReceiveInbox("codex", false, false, 20, false)
	if err != nil || messages.Total != 0 {
		t.Fatalf("inbox = %+v, err = %v; want zero messages", messages, err)
	}
}

func TestRequestIDCanonicalInteger(t *testing.T) {
	for _, tc := range []struct {
		value any
		want  string
	}{
		{json.Number("-0"), requestID(json.Number("0"))},
		{json.Number("-0.0e6"), requestID(json.Number("0"))},
		{json.Number("1.00e1"), requestID(json.Number("10"))},
		{json.Number("120E-1"), requestID(json.Number("12"))},
		{json.Number("-2.5e1"), requestID(json.Number("-25"))},
		{json.Number("10000000000000000000000000000000000000"), requestID(json.Number("1e37"))},
		{json.Number("9007199254740993"), "n:9007199254740993e0"},
		{json.Number("9007199254740992"), "n:9007199254740992e0"},
		{json.Number("1.1"), ""},
		{json.Number("12e-1"), ""},
		{json.Number("1e9223372036854775807"), "n:1e9223372036854775807"},
		{json.Number("10e9223372036854775807"), requestID(json.Number("1e9223372036854775808"))},
		{json.Number("10e9999999999999999999"), requestID(json.Number("1e10000000000000000000"))},
		{json.Number("0.1e10000000000000000000"), requestID(json.Number("1e9999999999999999999"))},
		{json.Number("1e-9223372036854775808"), ""},
		{"0", "s:0"},
		{true, ""},
	} {
		if got := requestID(tc.value); got != tc.want {
			t.Errorf("requestID(%v) = %q, want %q", tc.value, got, tc.want)
		}
	}
}

func TestMCPDuplicateMessageRequestOnlyWritesOncePerSession(t *testing.T) {
	d := &dispatch.Dispatcher{Board: board.New(filepath.Join(t.TempDir(), "board.json"))}
	for i := 0; i < 2; i++ {
		input, responses, finish := startTestStream(t, func(ctx context.Context, req jsonrpc.Request) map[string]any {
			return Handle(ctx, d, req)
		})
		writeRequest(t, input, testSend)
		responses.requireID(t, float64(2))
		writeRequest(t, input, testSend)
		finish()
		if len(responses) != 0 {
			t.Fatal("duplicate request produced a response")
		}
	}
	messages, err := d.Board.ReceiveInbox("codex", false, false, 20, false)
	if err != nil || messages.Total != 2 {
		t.Fatalf("inbox = %+v, err = %v; want one message per session", messages, err)
	}
}
