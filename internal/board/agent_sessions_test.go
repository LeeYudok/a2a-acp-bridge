package board

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func newTestBoard(t *testing.T) *Board {
	t.Helper()
	return New(filepath.Join(t.TempDir(), "board.json"))
}

// TestRegisterAgentSessionReusesWindow 는 세션 ID 없이 다시 등록하면 같은 에이전트·작업 폴더의 열린 세션을
// 재사용하는지 본다. 대화형 창을 다시 열어도 대기 도구를 새로 띄우지 않게 하려는 것이다(#91).
func TestRegisterAgentSessionReusesWindow(t *testing.T) {
	b := newTestBoard(t)
	first, err := b.RegisterAgentSession("", "agy", "/work/a")
	if err != nil {
		t.Fatalf("RegisterAgentSession 실패: %v", err)
	}
	if first.SessionID == "" {
		t.Fatal("session_id 가 발급되지 않았습니다")
	}
	again, err := b.RegisterAgentSession("", "agy", "/work/a")
	if err != nil {
		t.Fatalf("재등록 실패: %v", err)
	}
	if again.SessionID != first.SessionID {
		t.Fatalf("같은 창을 재사용해야 합니다: %s != %s", again.SessionID, first.SessionID)
	}
	other, err := b.RegisterAgentSession("", "agy", "/work/b")
	if err != nil {
		t.Fatalf("다른 폴더 등록 실패: %v", err)
	}
	if other.SessionID == first.SessionID {
		t.Fatal("작업 폴더가 다르면 별도 세션이어야 합니다")
	}
	sessions, err := b.ListAgentSessions(false)
	if err != nil || len(sessions) != 2 {
		t.Fatalf("세션 수 = %d (err=%v), 원하는 값 2", len(sessions), err)
	}
}

func TestRegisterAgentSessionRejectsInvalidAgent(t *testing.T) {
	b := newTestBoard(t)
	for _, id := range []string{"", "user", "AGY", "-agy"} {
		if _, err := b.RegisterAgentSession("", id, "/work"); err == nil {
			t.Fatalf("agent_id=%q 를 받아들임", id)
		}
	}
}

func TestCloseAgentSession(t *testing.T) {
	b := newTestBoard(t)
	sess, err := b.RegisterAgentSession("", "agy", "/work")
	if err != nil {
		t.Fatalf("등록 실패: %v", err)
	}
	if _, err := b.CloseAgentSession(sess.SessionID); err != nil {
		t.Fatalf("CloseAgentSession 실패: %v", err)
	}
	open, err := b.ListAgentSessions(false)
	if err != nil || len(open) != 0 {
		t.Fatalf("열린 세션 = %d (err=%v), 원하는 값 0", len(open), err)
	}
	if _, err := b.CloseAgentSession("sess-missing"); err == nil {
		t.Fatal("없는 세션 닫기를 받아들임")
	}
	all, err := b.ListAgentSessions(true)
	if err != nil || len(all) != 1 || !all[0].Closed {
		t.Fatalf("include_closed 결과 불일치: %+v (err=%v)", all, err)
	}
}

// TestWaitMessagesReceivesLateMessage 는 대기 중에 도착한 메시지를 기다렸다가 돌려주는지 본다(#91 핵심).
func TestWaitMessagesReceivesLateMessage(t *testing.T) {
	b := newTestBoard(t)
	sess, err := b.RegisterAgentSession("", "agy", "/work")
	if err != nil {
		t.Fatalf("등록 실패: %v", err)
	}
	go func() {
		time.Sleep(150 * time.Millisecond)
		_, _ = b.SendContractMessage(context.Background(), Message{
			FromAgent: "codex", ToAgent: "agy", Intent: "sync", Content: "깨어나세요", ToSession: sess.SessionID,
		}, false)
	}()
	start := time.Now()
	in, err := b.WaitMessages(context.Background(), sess.SessionID, "agy", true, true, 20, 5*time.Second)
	if err != nil {
		t.Fatalf("WaitMessages 실패: %v", err)
	}
	if len(in.Messages) != 1 || in.Messages[0].Content != "깨어나세요" {
		t.Fatalf("메시지 불일치: %+v", in)
	}
	if in.Messages[0].ReadAt == 0 {
		t.Fatal("mark_read=true 면 읽음 처리되어야 합니다")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("대기 시간이 상한을 넘었습니다")
	}
	touched, err := b.ListAgentSessions(false)
	if err != nil || len(touched) != 1 || touched[0].LastSeenAt == 0 {
		t.Fatalf("대기 중 활동 시각이 남아야 합니다: %+v (err=%v)", touched, err)
	}
}

func TestWaitMessagesTimesOut(t *testing.T) {
	b := newTestBoard(t)
	if _, err := b.RegisterAgentSession("", "agy", "/work"); err != nil {
		t.Fatalf("등록 실패: %v", err)
	}
	start := time.Now()
	in, err := b.WaitMessages(context.Background(), "", "agy", true, true, 20, 300*time.Millisecond)
	if err != nil {
		t.Fatalf("WaitMessages 실패: %v", err)
	}
	if len(in.Messages) != 0 {
		t.Fatalf("메시지가 없어야 합니다: %+v", in)
	}
	if time.Since(start) < 250*time.Millisecond {
		t.Fatalf("timeout 전에 돌아왔습니다: %s", time.Since(start))
	}
	// timeout=0 은 기다리지 않고 바로 조회한다.
	start = time.Now()
	if _, err := b.WaitMessages(context.Background(), "", "agy", true, true, 20, 0); err != nil {
		t.Fatalf("timeout=0 실패: %v", err)
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatalf("timeout=0 인데 기다렸습니다: %s", time.Since(start))
	}
}

func TestWaitMessagesCancellation(t *testing.T) {
	b := newTestBoard(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	if _, err := b.WaitMessages(ctx, "", "agy", true, true, 20, 5*time.Second); err == nil {
		t.Fatal("취소된 대기가 오류를 돌려주지 않았습니다")
	}
}

// TestWaitMessagesRoutesBySession 은 같은 에이전트의 두 창이 서로의 메시지를 받지 않고,
// to_session 이 없는 옛 메시지는 에이전트 단위로 받는지 본다(#91 라우팅).
func TestWaitMessagesRoutesBySession(t *testing.T) {
	b := newTestBoard(t)
	one, err := b.RegisterAgentSession("", "agy", "/work/one")
	if err != nil {
		t.Fatalf("등록 실패: %v", err)
	}
	two, err := b.RegisterAgentSession("", "agy", "/work/two")
	if err != nil {
		t.Fatalf("등록 실패: %v", err)
	}
	if _, err := b.SendContractMessage(context.Background(), Message{
		FromAgent: "codex", ToAgent: "agy", Intent: "sync", Content: "2번 창앞", ToSession: two.SessionID,
	}, false); err != nil {
		t.Fatalf("세션 지정 메시지 전송 실패: %v", err)
	}
	in, err := b.WaitMessages(context.Background(), one.SessionID, "agy", true, false, 20, 0)
	if err != nil {
		t.Fatalf("WaitMessages 실패: %v", err)
	}
	if len(in.Messages) != 0 {
		t.Fatalf("다른 창 앞 메시지를 받았습니다: %+v", in.Messages)
	}
	got, err := b.WaitMessages(context.Background(), two.SessionID, "agy", true, true, 20, 0)
	if err != nil {
		t.Fatalf("WaitMessages 실패: %v", err)
	}
	if len(got.Messages) != 1 {
		t.Fatalf("2번 창은 메시지 1건을 받아야 합니다: %+v", got.Messages)
	}

	// to_session 없는 옛 메시지는 에이전트 단위로 두 창 모두에서 보인다.
	if _, err := b.SendContractMessage(context.Background(), Message{
		FromAgent: "codex", ToAgent: "agy", Intent: "sync", Content: "에이전트 전체",
	}, false); err != nil {
		t.Fatalf("에이전트 메시지 전송 실패: %v", err)
	}
	for _, sid := range []string{one.SessionID, two.SessionID} {
		in, err := b.WaitMessages(context.Background(), sid, "agy", true, false, 20, 0)
		if err != nil {
			t.Fatalf("WaitMessages 실패: %v", err)
		}
		if len(in.Messages) != 1 || in.Messages[0].Content != "에이전트 전체" {
			t.Fatalf("%s: 옛 메시지를 에이전트 단위로 받아야 합니다: %+v", sid, in.Messages)
		}
	}
}

func TestWaitMessagesRejectsBadArguments(t *testing.T) {
	b := newTestBoard(t)
	if _, err := b.WaitMessages(context.Background(), "", "", true, true, 20, time.Second); err == nil {
		t.Fatal("session_id·agent_id 없이 대기를 받아들임")
	}
	if _, err := b.WaitMessages(context.Background(), "", "agy", true, true, 20, -time.Second); err == nil {
		t.Fatal("음수 timeout 을 받아들임")
	}
}
