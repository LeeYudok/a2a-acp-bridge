package dispatch

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// TestRegisterSessionAndWaitRoute 는 대화형 세션 등록 도구와 Long-Poll 대기 도구가
// 세션 단위로 라우팅되는지 본다(#91).
func TestRegisterSessionAndWaitRoute(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	ctx := context.Background()

	raw, err := d.CallTool(ctx, "a2a_register_session", map[string]any{"agent_id": "agy", "workspace": "/w/one"})
	if err != nil {
		t.Fatalf("a2a_register_session 실패: %v", err)
	}
	one := raw.(AgentSession).Session
	if one.SessionID == "" || one.Agent != "agy" {
		t.Fatalf("세션 응답 불일치: %+v", one)
	}
	raw, err = d.CallTool(ctx, "a2a_register_session", map[string]any{"agent_id": "agy", "workspace": "/w/two"})
	if err != nil {
		t.Fatalf("a2a_register_session 실패: %v", err)
	}
	two := raw.(AgentSession).Session

	if _, err := d.CallTool(ctx, "a2a_send_message", map[string]any{
		"from_agent": "codex", "to_agent": "agy", "intent": "sync", "content": "2번 창", "to_session": two.SessionID,
	}); err != nil {
		t.Fatalf("a2a_send_message 실패: %v", err)
	}

	raw, err = d.CallTool(ctx, "a2a_wait_message", map[string]any{"session_id": one.SessionID, "timeout_ms": 0})
	if err != nil {
		t.Fatalf("a2a_wait_message 실패: %v", err)
	}
	if res := raw.(WaitMessageResponse); !res.TimedOut || res.Count != 0 || res.AgentID != "agy" {
		t.Fatalf("1번 창은 메시지가 없어야 합니다: %+v", res)
	}
	raw, err = d.CallTool(ctx, "a2a_wait_message", map[string]any{"session_id": two.SessionID, "timeout_ms": 0})
	if err != nil {
		t.Fatalf("a2a_wait_message 실패: %v", err)
	}
	res := raw.(WaitMessageResponse)
	if res.TimedOut || res.Count != 1 || res.Messages[0].Content != "2번 창" {
		t.Fatalf("2번 창 응답 불일치: %+v", res)
	}
}

// TestWaitMessageWakesOnLateMessage 는 대기 중 도착한 메시지로 깨어나는지(Reactive Wakeup) 본다.
func TestWaitMessageWakesOnLateMessage(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	ctx := context.Background()
	raw, err := d.CallTool(ctx, "a2a_register_session", map[string]any{"agent_id": "agy", "workspace": "/w"})
	if err != nil {
		t.Fatalf("a2a_register_session 실패: %v", err)
	}
	sess := raw.(AgentSession).Session

	go func() {
		time.Sleep(150 * time.Millisecond)
		_, _ = d.CallTool(context.Background(), "a2a_send_message", map[string]any{
			"from_agent": "codex", "to_agent": "agy", "intent": "sync", "content": "깨어나기", "to_session": sess.SessionID,
		})
	}()
	start := time.Now()
	raw, err = d.CallTool(ctx, "a2a_wait_message", map[string]any{"session_id": sess.SessionID, "timeout_ms": 5000})
	if err != nil {
		t.Fatalf("a2a_wait_message 실패: %v", err)
	}
	res := raw.(WaitMessageResponse)
	if res.TimedOut || res.Count != 1 || res.Messages[0].Content != "깨어나기" {
		t.Fatalf("응답 불일치: %+v", res)
	}
	if res.WaitedMS <= 0 || time.Since(start) > 5*time.Second {
		t.Fatalf("대기 시간 기록이 이상합니다: %d", res.WaitedMS)
	}
}

func TestWaitMessageTimeoutParsing(t *testing.T) {
	cases := []struct {
		name string
		args map[string]any
		want time.Duration
		ok   bool
	}{
		{"default", map[string]any{}, board.DefaultWaitTimeout, true},
		{"ms", map[string]any{"timeout_ms": json.Number("1500")}, 1500 * time.Millisecond, true},
		{"seconds", map[string]any{"timeout_seconds": 2}, 2 * time.Second, true},
		{"zero", map[string]any{"timeout_ms": 0}, 0, true},
		{"ms overrides seconds", map[string]any{"timeout_ms": 10, "timeout_seconds": 5}, 10 * time.Millisecond, true},
		{"ms too large", map[string]any{"timeout_ms": 600001}, 0, false},
		{"negative", map[string]any{"timeout_ms": -1}, 0, false},
		{"fraction", map[string]any{"timeout_ms": 1.5}, 0, false},
		{"string", map[string]any{"timeout_ms": "1000"}, 0, false},
		{"seconds too large", map[string]any{"timeout_seconds": 601}, 0, false},
	}
	for _, tc := range cases {
		got, err := waitTimeout(tc.args)
		if tc.ok && (err != nil || got != tc.want) {
			t.Fatalf("%s: got=%s err=%v, want=%s", tc.name, got, err, tc.want)
		}
		if !tc.ok && err == nil {
			t.Fatalf("%s: 오류를 돌려주지 않았습니다(got=%s)", tc.name, got)
		}
	}
}

func TestSendMessageRejectsUnknownSession(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	_, err := d.CallTool(context.Background(), "a2a_send_message", map[string]any{
		"from_agent": "codex", "to_agent": "agy", "intent": "sync", "content": "x", "to_session": "sess-nope",
	})
	if err == nil {
		t.Fatal("등록되지 않은 세션으로 보내기를 받아들임")
	}
}

func TestListAndCloseSessionTools(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	ctx := context.Background()
	raw, err := d.CallTool(ctx, "a2a_register_session", map[string]any{"agent_id": "agy", "workspace": "/w"})
	if err != nil {
		t.Fatalf("등록 실패: %v", err)
	}
	sess := raw.(AgentSession).Session

	raw, err = d.CallTool(ctx, "a2a_list_sessions", map[string]any{})
	if err != nil {
		t.Fatalf("a2a_list_sessions 실패: %v", err)
	}
	if list := raw.(SessionListResponse).Sessions; len(list) != 1 || list[0].SessionID != sess.SessionID {
		t.Fatalf("세션 목록 불일치: %+v", list)
	}
	if _, err := d.CallTool(ctx, "a2a_close_session", map[string]any{"session_id": sess.SessionID}); err != nil {
		t.Fatalf("a2a_close_session 실패: %v", err)
	}
	raw, err = d.CallTool(ctx, "a2a_list_sessions", map[string]any{})
	if err != nil {
		t.Fatalf("a2a_list_sessions 실패: %v", err)
	}
	if list := raw.(SessionListResponse).Sessions; len(list) != 0 {
		t.Fatalf("닫힌 세션은 빠져야 합니다: %+v", list)
	}
	if _, err := d.CallTool(ctx, "a2a_close_session", map[string]any{}); err == nil {
		t.Fatal("session_id 없이 닫기를 받아들임")
	}
}

// TestWaitMessageDefaultsAgentFromCaller 는 session_id 없이 부르면 Dispatcher.Caller 를 대상으로 쓰는지 본다.
func TestWaitMessageDefaultsAgentFromCaller(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	d.Caller = "agy"
	if _, err := d.Board.SendContractMessage(context.Background(), board.Message{
		FromAgent: "codex", ToAgent: "agy", Intent: "sync", Content: "발신자 추정",
	}, false); err != nil {
		t.Fatalf("전송 실패: %v", err)
	}
	raw, err := d.CallTool(context.Background(), "a2a_wait_message", map[string]any{"timeout_ms": 0})
	if err != nil {
		t.Fatalf("a2a_wait_message 실패: %v", err)
	}
	res := raw.(WaitMessageResponse)
	if res.AgentID != "agy" || res.Count != 1 {
		t.Fatalf("발신자 추정 대기 불일치: %+v", res)
	}
	if _, err := d.CallTool(context.Background(), "a2a_wait_message", map[string]any{"timeout_ms": 0, "from_agent": "user"}); err == nil {
		t.Fatal("대상이 user 뿐이면 거절해야 합니다")
	}
}

func TestWaitMessageToolsSchema(t *testing.T) {
	for _, name := range []string{"a2a_register_session", "a2a_list_sessions", "a2a_close_session", "a2a_wait_message"} {
		toolProps(t, name)
	}
	props, _ := toolProps(t, "a2a_wait_message")
	for _, key := range []string{"session_id", "agent_id", "timeout_ms", "timeout_seconds", "unread_only", "mark_read"} {
		if _, ok := props[key]; !ok {
			t.Fatalf("a2a_wait_message 에 %s 인자가 없습니다", key)
		}
	}
}
