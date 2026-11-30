package dispatch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

func settlementClaude(t *testing.T, onSettlement string) {
	t.Helper()
	script := filepath.Join(t.TempDir(), "claude")
	body := `#!/bin/sh
prompt=$(cat)
note=$(printf '%s\n' "$prompt" | sed -n 's/.*[[:space:]` + "`" + `]\(\.dok3-settlement-[a-z0-9-]*\.md\).*/\1/p')
if [ -n "$note" ]; then
  case " $* " in
    *" --resume sess-settle "*) ;;
    *) exit 3 ;;
  esac
  ` + onSettlement + `
else
  printf '%s\n' '{"type":"result","result":"original reply","session_id":"sess-settle"}'
fi
`
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_CLAUDE_COMMAND", script)
}

func TestSettlementWritesNoteBeforeHandoff(t *testing.T) {
	writeCards(t, finisherCard)
	settlementClaude(t, `printf 'done: checked file; left: run tests\n' > "$note"; printf '%s\n' '{"type":"result","result":"notes written","session_id":"sess-settle"}'`)
	d := newTestDispatcher(t, nil)
	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_claude", map[string]any{
		"prompt": "finish", "permission_mode": "acceptEdits", "max_attempts": 1.0, "fallback": []any{"finisher"},
	})
	if err != nil {
		t.Fatal(err)
	}
	task := mustTask(t, d, raw.(ClaudeDelegateResult).TaskID)
	name := ".dok3-settlement-" + task.TaskID + "-claude.md"
	note, err := os.ReadFile(filepath.Join(task.Job.Cwd, name))
	if err != nil || !strings.Contains(string(note), "left: run tests") {
		t.Fatalf("note = %q: %v", note, err)
	}
	if task.State != "completed" || task.Job.Attempts != 1 || len(task.Job.Handoffs) != 1 || !strings.Contains(task.Job.Handoffs[0], name) {
		t.Fatalf("state = %s, attempts = %d, handoffs = %v", task.State, task.Job.Attempts, task.Job.Handoffs)
	}
}

func TestSettlementDeadlineKeepsWrittenNoteForRecovery(t *testing.T) {
	settlementClaude(t, `printf 'progress\n' > "$note"; exec sleep 30`)
	d := newTestDispatcher(t, nil)
	d.AsyncTimeout = 2 * time.Second
	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_claude", map[string]any{
		"prompt": "finish", "permission_mode": "acceptEdits", "max_attempts": 1.0, "async": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	d.Wait()
	id := raw.(ClaudeDelegateResult).TaskID
	task := mustTask(t, d, id)
	s := task.Job.Settlement
	if task.State != "working" || task.Job.Phase != board.JobSettling || task.Job.Runner != "" ||
		s == nil || s.Note == "" || s.Attempts != 1 || task.Job.Attempts != 1 {
		t.Fatalf("state = %s, job = %+v, settlement = %+v", task.State, task.Job, s)
	}

	d.AsyncTimeout = 0
	report, err := d.RecoverJobs()
	if err != nil || len(report.Resumed) != 1 {
		t.Fatalf("recover = %+v: %v", report, err)
	}
	d.Wait()
	task = mustTask(t, d, id)
	if task.State != "input-required" || task.Job.Settlement.Attempts != 1 || task.Job.Settlement.Note != s.Note ||
		!strings.Contains(task.Messages[len(task.Messages)-1].Content, "original reply") {
		t.Fatalf("state = %s, job = %+v, settlement = %+v", task.State, task.Job, task.Job.Settlement)
	}
}

func TestSettlementWithoutNoteUsesOnlySeparateBudget(t *testing.T) {
	settlementClaude(t, `printf '%s\n' '{"type":"result","result":"nothing written","session_id":"sess-settle"}'`)
	d := newTestDispatcher(t, nil)
	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_claude", map[string]any{
		"prompt": "finish", "permission_mode": "acceptEdits", "max_attempts": 1.0,
	})
	if err != nil {
		t.Fatal(err)
	}
	task := mustTask(t, d, raw.(ClaudeDelegateResult).TaskID)
	s := task.Job.Settlement
	if task.State != "input-required" || task.Job.Attempts != 1 || s == nil || s.Attempts != maxSettlementAttempts || s.Note != "" {
		t.Fatalf("state = %s, attempts = %d, settlement = %+v", task.State, task.Job.Attempts, s)
	}
}

func TestSettlementExplicitCancelKeepsWrittenNote(t *testing.T) {
	settlementClaude(t, `printf 'progress\n' > "$note"; exec sleep 30`)
	d := newTestDispatcher(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := d.CallTool(ctx, "a2a_delegate_to_claude", map[string]any{
			"prompt": "finish", "permission_mode": "acceptEdits", "max_attempts": 1.0,
		})
		result <- err
	}()
	var name string
	for name == "" && ctx.Err() == nil {
		paths, _ := filepath.Glob(filepath.Join(d.DefaultCwd, ".dok3-settlement-*.md"))
		if len(paths) == 1 {
			name = filepath.Base(paths[0])
			cancel()
		} else {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if err := <-result; !errors.Is(err, context.Canceled) || name == "" {
		t.Fatalf("cancel error = %v, note = %q", err, name)
	}
	id := strings.TrimSuffix(strings.TrimPrefix(name, ".dok3-settlement-"), "-claude.md")
	task := mustTask(t, d, id)
	if task.State != "canceled" || task.Job.Settlement == nil || task.Job.Settlement.Note != name {
		t.Fatalf("state = %s, settlement = %+v", task.State, task.Job.Settlement)
	}
}
