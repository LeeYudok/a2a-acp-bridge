package board

import (
	"path/filepath"
	"testing"
)

// TestMessageKeepsTerminalTaskState 는 끝난 작업에 메시지를 남겨도 상태가 되살아나지 않는지 본다(#116)
func TestMessageKeepsTerminalTaskState(t *testing.T) {
	b := New(filepath.Join(t.TempDir(), "board.json"))
	q, err := b.SendMessage("claude", "codex", "일", "delegate", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.UpsertTask("", "", "", "failed", q.TaskID, ""); err != nil {
		t.Fatal(err)
	}
	for _, intent := range []string{"sync", "reply", "delegate"} {
		if _, err := b.SendMessage("codex", "claude", "보고", intent, q.TaskID); err != nil {
			t.Fatal(err)
		}
	}
	task, err := b.GetTask(q.TaskID)
	if err != nil || task.State != "failed" {
		t.Fatalf("끝난 작업 상태 = %s, %v; want failed", task.State, err)
	}
	if _, err := b.UpsertTask("", "", "", "submitted", q.TaskID, ""); err != nil {
		t.Fatal(err)
	}
	if task, _ = b.GetTask(q.TaskID); task.State != "submitted" {
		t.Fatalf("명시 갱신은 상태를 바꿔야 한다: %s", task.State)
	}
}
