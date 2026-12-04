package cli

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

func TestQueueCLISubcommands(t *testing.T) {
	jobsPath := filepath.Join(t.TempDir(), "jobs.json")
	if err := os.WriteFile(jobsPath, []byte(`{"prompt_contract":"off","require_evidence":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_JOBS_FILE", jobsPath)
	t.Setenv("A2A_POOL_FILE", filepath.Join(t.TempDir(), "pool.json"))
	t.Setenv("A2A_AGENTS_FILE", filepath.Join(t.TempDir(), "agents.json"))

	d := &dispatch.Dispatcher{
		Board:      board.New(filepath.Join(t.TempDir(), "board.json")),
		DefaultCwd: t.TempDir(),
		Caller:     "user",
	}
	defer d.Close()

	if err := dispatchSubcommand(context.Background(), d, d.DefaultCwd, "queue", []string{
		"enqueue", "-priority", "5", "-issue", "#108", "-scope", "cli-test", "pending task",
	}); err != nil {
		t.Fatalf("queue enqueue: %v", err)
	}
	state, tasks, err := d.Board.SchedulerStatus()
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || state.Reason != board.ReasonAwaitingApproval {
		t.Fatalf("after enqueue: state=%+v tasks=%d", state, len(tasks))
	}
	if err := dispatchSubcommand(context.Background(), d, d.DefaultCwd, "queue", []string{"status"}); err != nil {
		t.Fatalf("queue status: %v", err)
	}
	if err := dispatchSubcommand(context.Background(), d, d.DefaultCwd, "queue", []string{"dispatch"}); err != nil {
		t.Fatalf("queue dispatch: %v", err)
	}
	if err := dispatchSubcommand(context.Background(), d, d.DefaultCwd, "queue", []string{"agent-return", "-agent", "codex"}); err != nil {
		t.Fatalf("queue agent-return: %v", err)
	}
	if err := dispatchSubcommand(context.Background(), d, d.DefaultCwd, "queue", []string{"bad-action"}); err == nil {
		t.Fatal("expected error for unknown queue subcommand")
	}
}
