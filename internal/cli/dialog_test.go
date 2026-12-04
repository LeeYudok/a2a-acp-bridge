package cli

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

// TestDialogAndWaitCommands 는 대화형 세션 등록·목록·닫기와 Long-Poll 대기 서브커맨드를 검사한다(#91).
func TestDialogAndWaitCommands(t *testing.T) {
	d := &dispatch.Dispatcher{Board: board.New(filepath.Join(t.TempDir(), "board.json")), DefaultCwd: t.TempDir()}
	ctx := context.Background()
	t.Setenv("A2A_AGENT_ID", "agy")

	if err := runDialogCmd(ctx, d, d.DefaultCwd, []string{"register"}); err != nil {
		t.Fatalf("dialog register 실패: %v", err)
	}
	sessions, err := d.Board.ListAgentSessions(false)
	if err != nil || len(sessions) != 1 || sessions[0].Agent != "agy" {
		t.Fatalf("등록된 세션 불일치: %+v (err=%v)", sessions, err)
	}
	sid := sessions[0].SessionID

	if err := runDialogCmd(ctx, d, d.DefaultCwd, []string{"list"}); err != nil {
		t.Fatalf("dialog list 실패: %v", err)
	}
	if err := runDialogCmd(ctx, d, d.DefaultCwd, []string{"bogus"}); err == nil {
		t.Fatal("알 수 없는 동작은 실패해야 합니다")
	}
	if err := runDialogCmd(ctx, d, d.DefaultCwd, []string{"close"}); err == nil {
		t.Fatal("세션 ID 없는 close 는 실패해야 합니다")
	}

	// timeout 0 은 기다리지 않는다.
	if err := runWaitCmd(ctx, d, []string{"-session", sid, "-timeout", "0s"}); err != nil {
		t.Fatalf("wait 실패: %v", err)
	}
	if err := runWaitCmd(ctx, d, []string{"-timeout", "11m"}); err == nil {
		t.Fatal("10분을 넘는 대기는 실패해야 합니다")
	}
	// 대상 없이 부르면 실패한다.
	t.Setenv("A2A_AGENT_ID", "")
	if err := runWaitCmd(ctx, d, []string{"-timeout", "0s"}); err == nil {
		t.Fatal("-session·-agent 없이 부르면 실패해야 합니다")
	}

	if err := runDialogCmd(ctx, d, d.DefaultCwd, []string{"close", sid}); err != nil {
		t.Fatalf("dialog close 실패: %v", err)
	}
	if open, _ := d.Board.ListAgentSessions(false); len(open) != 0 {
		t.Fatalf("닫힌 세션이 남았습니다: %+v", open)
	}
}

// TestWaitCmdWakesOnLateMessage 는 대기 중 도착한 메시지로 wait 가 끝나는지 본다.
func TestWaitCmdWakesOnLateMessage(t *testing.T) {
	d := &dispatch.Dispatcher{Board: board.New(filepath.Join(t.TempDir(), "board.json")), DefaultCwd: t.TempDir()}
	ctx := context.Background()
	sess, err := d.Board.RegisterAgentSession("", "agy", d.DefaultCwd)
	if err != nil {
		t.Fatalf("등록 실패: %v", err)
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		_, _ = d.CallTool(context.Background(), "a2a_send_message", map[string]any{
			"from_agent": "codex", "to_agent": "agy", "intent": "sync", "content": "일어나", "to_session": sess.SessionID,
		})
	}()
	start := time.Now()
	if err := runWaitCmd(ctx, d, []string{"-session", sess.SessionID, "-timeout", "5s"}); err != nil {
		t.Fatalf("wait 실패: %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("대기 상한을 넘었습니다")
	}
	unread, err := d.Board.ReceiveMessages("agy", true, false, 0)
	if err != nil {
		t.Fatalf("ReceiveMessages 실패: %v", err)
	}
	if len(unread) != 0 {
		t.Fatalf("wait 는 기본으로 읽음 처리해야 합니다: %+v", unread)
	}
}
