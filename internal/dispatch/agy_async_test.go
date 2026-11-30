package dispatch

import (
	"context"
	"testing"
	"time"

	"github.com/LeeYudok/dok3-orchestrator/internal/acp/acptest"
	"github.com/LeeYudok/dok3-orchestrator/internal/board"
)

// startHeldAgyTask 는 취소될 때까지 끝나지 않는 비동기 AGY 작업을 시작하고,
// 보드에 세션 ID 가 기록될 때까지 기다린 작업을 반환한다.
func startHeldAgyTask(t *testing.T, d *Dispatcher) board.Task {
	t.Helper()
	r, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{
		"prompt": "긴 작업 " + acptest.HoldPrompt, "async": true,
	})
	if err != nil {
		t.Fatalf("비동기 위임 실패: %v", err)
	}
	taskID := r.(AgyDelegateResult).TaskID
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		task, err := d.Board.GetTask(taskID)
		if err != nil {
			t.Fatalf("작업 조회 실패: %v", err)
		}
		if task.SessionRef != "" {
			return task
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("실행 중 작업 %s 의 session_ref 가 비어 있음", taskID)
	return board.Task{}
}

func TestAsyncAgyTaskExposesSessionWhileRunning(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	task := startHeldAgyTask(t, d)
	if task.State != "working" {
		t.Fatalf("실행 중 상태 = %q, 원하는 값 working", task.State)
	}
	status, err := d.CallTool(context.Background(), "acp_session_control", map[string]any{"action": "status"})
	if err != nil {
		t.Fatalf("status 실패: %v", err)
	}
	found := false
	for _, w := range status.(SessionControlResult).Workers {
		if w.SessionID == task.SessionRef && w.ActivePrompt {
			found = true
		}
	}
	if !found {
		t.Fatalf("session_ref %q 와 일치하는 활성 워커가 없음", task.SessionRef)
	}
	if _, err := d.CallTool(context.Background(), "acp_session_control", map[string]any{"action": "cancel", "session": task.SessionRef}); err != nil {
		t.Fatalf("cancel 실패: %v", err)
	}
	d.Wait()
}

func TestCancelledAsyncAgyTaskIsNotCompleted(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	task := startHeldAgyTask(t, d)
	if _, err := d.CallTool(context.Background(), "acp_session_control", map[string]any{"action": "cancel", "session": task.SessionRef}); err != nil {
		t.Fatalf("cancel 실패: %v", err)
	}
	d.Wait()
	got, err := d.Board.GetTask(task.TaskID)
	if err != nil {
		t.Fatalf("작업 조회 실패: %v", err)
	}
	if got.State != "canceled" {
		t.Fatalf("취소 후 상태 = %q, 원하는 값 canceled", got.State)
	}
	last := got.Messages[len(got.Messages)-1]
	if last.Content == "" {
		t.Fatal("취소 응답 본문이 비어 있음")
	}
}
