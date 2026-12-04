package dispatch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/acp/acptest"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/turnwatch"
)

func TestCodexStallResumesStreamedThread(t *testing.T) {
	writeJobsOffContract(t, `{"stall_timeout":"2s"}`)
	writeCards(t, `[]`)
	old := retryBackoff
	retryBackoff = func(int) time.Duration { return 0 }
	t.Cleanup(func() { retryBackoff = old })
	script := filepath.Join(t.TempDir(), "codex")
	err := os.WriteFile(script, []byte(`#!/bin/sh
printf "%s\n" "$*" >> "$0.args"
case " $* " in
  *" exec resume "*"th-stalled "*)
    printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"resumed\nDOK3_DONE"}}'
    ;;
  *)
    printf '%s\n' '{"type":"thread.started","thread_id":"th-stalled"}'
    exec sleep 30
    ;;
esac
`), 0o700)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_CODEX_COMMAND", script)
	t.Setenv("A2A_CODEX_AGENT_ID", "")
	d := newTestDispatcher(t, nil)
	out, err := d.callDelegateCodex(context.Background(), map[string]any{"prompt": "end", "max_attempts": 2.0})
	if err != nil {
		raw, _ := os.ReadFile(script + ".args")
		t.Fatalf("%v; args = %q", err, raw)
	}
	task := mustTask(t, d, out.TaskID)
	if task.State != "completed" || task.Job.Attempts != 2 || task.SessionRef != "th-stalled" || out.Response != "resumed" {
		t.Fatalf("retry = %s, attempts = %d, thread = %q, response = %q", task.State, task.Job.Attempts, task.SessionRef, out.Response)
	}
}

func TestACPStallFallsBackInsteadOfCanceling(t *testing.T) {
	writeJobsOffContract(t, `{"stall_timeout":"250ms"}`)
	writeCards(t, finisherCard)
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{
		"prompt": acptest.HoldPrompt, "fallback": []any{"finisher"}, "max_attempts": 1.0, "mode": "plan",
	})
	if task.State != "completed" || task.Assignee != "finisher" || len(task.Job.Handoffs) != 1 {
		t.Fatalf("stalled task = %s, agent = %s, handoffs = %v", task.State, task.Assignee, task.Job.Handoffs)
	}
}

func TestClaudeTurnTimeoutDoesNotCancelParent(t *testing.T) {
	writeFakeClaude(t, "exec sleep 30\n")
	parent, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := runWatchedTurn(parent, claudeBackend{}, &agyTurn{}, board.TaskJob{StallTimeout: "100ms"}, "wait", nil)
	if !errors.Is(err, turnwatch.ErrStalled) || parent.Err() != nil {
		t.Fatalf("turn error = %v, parent error = %v", err, parent.Err())
	}
}

func TestExplicitACPCancelWinsOverStall(t *testing.T) {
	writeJobsOffContract(t, `{"stall_timeout":"2s"}`)
	log := filepath.Join(t.TempDir(), "methods.log")
	acptest.LogMethods(t, log)
	writeCards(t, finisherCard)
	d := newTestDispatcher(t, newMockPool(t))
	out, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{
		"prompt": acptest.IgnoreCancel, "fallback": []any{"finisher"}, "max_attempts": 1.0, "async": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	limit := time.Now().Add(5 * time.Second)
	for {
		raw, _ := os.ReadFile(log)
		if strings.Contains(string(raw), "session/prompt") {
			break
		}
		if time.Now().After(limit) {
			t.Fatal("worker did not receive the prompt")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := d.CallTool(context.Background(), "acp_session_control", map[string]any{"action": "cancel", "session": "sess-mock-1"}); err != nil {
		t.Fatal(err)
	}
	d.Wait()
	task := mustTask(t, d, out.(AgyDelegateResult).TaskID)
	if task.State != "canceled" || task.Job.Attempts != 1 || len(task.Job.Handoffs) != 0 {
		t.Fatalf("task = %s, attempts = %d, handoffs = %v", task.State, task.Job.Attempts, task.Job.Handoffs)
	}
}
