package cli

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

func TestHandoffCLICommands(t *testing.T) {
	dir := t.TempDir()
	agentsFile := filepath.Join(dir, "agents.json")
	if err := os.WriteFile(agentsFile, []byte(`[{"id":"claude","availability":"available","executor":{"type":"command","command":["sh","-c","echo ok"],"prompt_mode":"stdin"}}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	jobsFile := filepath.Join(dir, "jobs.json")
	if err := os.WriteFile(jobsFile, []byte(`{"prompt_contract":"off","require_evidence":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_AGENTS_FILE", agentsFile)
	t.Setenv("A2A_JOBS_FILE", jobsFile)
	b := board.New(filepath.Join(dir, "board.json"))
	d := &dispatch.Dispatcher{Board: b, DefaultCwd: dir}
	task, err := b.UpsertTask("user", "codex", "이슈 #106 CLI 인계", "working", "", "th-cli")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.UpdateTaskJob(task.TaskID, &board.TaskJob{
		Agent: "codex", Prompt: "이슈 #106", Cwd: dir,
		Resume: board.ResumeSession, Phase: board.JobRunning, MaxAttempts: 3, Fallback: []string{"claude"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := runHandoffCmd(context.Background(), d, []string{"status", task.TaskID}); err != nil {
		t.Fatalf("handoff status 실패: %v", err)
	}
	if err := runHandoffCmd(context.Background(), d, []string{"initiate", "-task-id", task.TaskID, "-from", "codex", "-metric", "context", "-wait-ack"}); err != nil {
		t.Fatalf("handoff initiate 실패: %v", err)
	}
	got, err := b.GetTask(task.TaskID)
	if err != nil || got.Job.Handoff == nil || got.Job.Handoff.Status != board.HandoffOffered {
		t.Fatalf("initiate 뒤 상태 = %+v (%v)", got, err)
	}
	if err := runHandoffCmd(context.Background(), d, []string{"respond", "-task-id", task.TaskID, "-handoff-id", got.Job.Handoff.ID, "-agent", "claude", "-accept"}); err != nil {
		t.Fatalf("handoff respond 실패: %v", err)
	}
	got, _ = b.GetTask(task.TaskID)
	if got.Assignee != "claude" || got.Job.Handoff.Status != board.HandoffCompleted {
		t.Fatalf("respond 뒤 상태 = assignee=%s handoff=%+v", got.Assignee, got.Job.Handoff)
	}
}
