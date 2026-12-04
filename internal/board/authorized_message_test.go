package board

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestParticipantMessageUsesCurrentOwnershipUnderWriteLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.json")
	writes, updates := New(path), New(path)
	task, err := updates.UpsertTask("codex", "agy", "job", "working", "task-fixture", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := updates.UpdateTaskJob(task.TaskID, &TaskJob{Phase: "running"}, func(task *Task) error {
		task.Assignee = "claude"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := writes.SendParticipantMessage(ctx, "agy", "codex", "previous participant", "reply", task.TaskID, ""); !errors.Is(err, ErrMessageTaskForbidden) {
		t.Fatalf("previous participant error = %v", err)
	}
	if _, err := writes.SendParticipantMessage(ctx, "claude", "codex", "current participant", "reply", task.TaskID, ""); err != nil {
		t.Fatal(err)
	}
	got, err := updates.GetTask(task.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "working" || got.Job.Phase != "running" || len(got.Messages) != 1 || got.Messages[0].FromAgent != "claude" {
		t.Fatalf("task = %#v; want one message and unchanged lifecycle", got)
	}
}

func TestUpdateParticipantTaskStateAndSessionAccess(t *testing.T) {
	b := New(filepath.Join(t.TempDir(), "board.json"))
	task, err := b.UpsertTask("codex", "agy", "work", "working", "", "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := b.UpdateParticipantTaskState(ctx, "claude", task.TaskID, "canceled"); !errors.Is(err, ErrMessageTaskForbidden) {
		t.Fatalf("non-participant update err = %v, want ErrMessageTaskForbidden", err)
	}
	if _, err := b.UpdateParticipantTaskState(ctx, "codex", "task-missing", "canceled"); !errors.Is(err, ErrMessageTaskForbidden) {
		t.Fatalf("missing task update err = %v, want ErrMessageTaskForbidden", err)
	}
	updated, err := b.UpdateParticipantTaskState(ctx, "agy", task.TaskID, "canceled")
	if err != nil || updated.State != "canceled" {
		t.Fatalf("participant update = %+v, %v; want canceled", updated, err)
	}

	ok, err := b.HasSessionAccess("codex", "sess-1")
	if err != nil || !ok {
		t.Fatalf("creator session access = %t, %v; want true", ok, err)
	}
	ok, err = b.HasSessionAccess("claude", "sess-1")
	if err != nil || ok {
		t.Fatalf("foreign session access = %t, %v; want false", ok, err)
	}
	owned, err := b.SessionOwnedByOther("claude", "sess-1")
	if err != nil || !owned {
		t.Fatalf("SessionOwnedByOther(claude) = %t, %v; want true", owned, err)
	}
}
