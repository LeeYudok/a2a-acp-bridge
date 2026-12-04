package a2a

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/LeeYudok/dok3orchestrator/internal/acp"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

// TestWaitMethodsOverHTTP 는 대화형 세션 등록과 Long-Poll 대기가 A2A HTTP 로도
// 호출되는지 본다(#91).
func TestWaitMethodsOverHTTP(t *testing.T) {
	t.Setenv("A2A_AGENTS_FILE", filepath.Join(t.TempDir(), "agents.json"))
	t.Setenv("A2A_POOL_FILE", filepath.Join(t.TempDir(), "pool.json"))
	d := &dispatch.Dispatcher{Board: board.New(filepath.Join(t.TempDir(), "board.json")), Pool: acp.NewSessionPool(nil), DefaultCwd: t.TempDir()}
	srv := httptest.NewServer(NewMux(d))
	defer srv.Close()

	post := func(body string) (int, map[string]any) {
		resp, err := http.Post(srv.URL+"/a2a", "application/json", bytes.NewBufferString(body))
		if err != nil {
			t.Fatalf("POST /a2a 실패: %v", err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	status, body := post(`{"jsonrpc":"2.0","id":1,"method":"a2a/session","params":{"agent_id":"agy"}}`)
	if status != http.StatusOK {
		t.Fatalf("a2a/session 상태코드 = %d, 원하는 값 200 (%v)", status, body)
	}
	result, _ := body["result"].(map[string]any)
	session, _ := result["session"].(map[string]any)
	sid, _ := session["session_id"].(string)
	if sid == "" {
		t.Fatalf("session_id 가 비었습니다: %v", body)
	}

	if _, err := d.CallTool(context.Background(), "a2a_send_message", map[string]any{
		"from_agent": "codex", "to_agent": "agy", "intent": "sync", "content": "http 대기", "to_session": sid,
	}); err != nil {
		t.Fatalf("메시지 전송 실패: %v", err)
	}
	status, body = post(`{"jsonrpc":"2.0","id":2,"method":"a2a/wait","params":{"session_id":"` + sid + `","timeout_ms":0}}`)
	if status != http.StatusOK {
		t.Fatalf("a2a/wait 상태코드 = %d, 원하는 값 200 (%v)", status, body)
	}
	result, _ = body["result"].(map[string]any)
	if count, _ := result["count"].(float64); count != 1 {
		t.Fatalf("a2a/wait 가 메시지 1건을 돌려줘야 합니다: %v", body)
	}

	status, body = post(`{"jsonrpc":"2.0","id":3,"method":"a2a/sessions","params":{}}`)
	if status != http.StatusOK {
		t.Fatalf("a2a/sessions 상태코드 = %d, 원하는 값 200 (%v)", status, body)
	}
}
