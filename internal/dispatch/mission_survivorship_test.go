package dispatch

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/notify"
)

func TestMissionSurvivesKillAndQuotaToLastSurvivor(t *testing.T) {
	d, repo, base := worktreeFixture(t)
	writeJobsOffContract(t, `{"max_attempts":1}`)
	writeCards(t, `[
		{"id":"codex-1","executor":{"type":"command","command":["sh","-c","cat >/dev/null; echo killed >&2; exit 1"],"prompt_mode":"stdin"}},
		{"id":"codex-2","executor":{"type":"command","command":["sh","-c","cat >/dev/null; echo '429 Too Many Requests: usage limit reached' >&2; exit 1"],"prompt_mode":"stdin"}},
		{"id":"agy-last","executor":{"type":"command","command":["sh","-c","cat >/dev/null; printf 'EVIDENCE: survivor.go:1\nUNVERIFIED: 없음\nDOK3_DONE\n'"],"prompt_mode":"stdin"}}
	]`)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	raw, err := d.CallTool(ctx, "a2a_delegate_group", map[string]any{
		"agents":        []any{"codex-1", "codex-2", "agy-last"},
		"cwd":           repo,
		"worktree_base": base,
		"prompt":        "임무 완수",
		"mission":       true,
		"from_agent":    "claude",
	})
	if err != nil {
		t.Fatalf("mission group failed: %v", err)
	}
	res := raw.(GroupResult)
	if len(res.Tasks) != 3 {
		t.Fatalf("tasks = %d, want 3", len(res.Tasks))
	}
	// Parallel mission execution may either hand off codex-1 -> codex-2 (429) -> agy-last
	// or skip codex-2 directly to agy-last if member 1 already put codex-2 into cooldown.
	// In both interleavings, every task completes on agy-last and codex-2 is cooled down.
	for i, member := range res.Group.Members {
		tk, err := d.Board.GetTask(member.TaskID)
		if err != nil {
			t.Fatalf("member %d GetTask: %v", i, err)
		}
		if tk.State != "completed" || tk.Assignee != "agy-last" || tk.Job.Agent != "agy-last" {
			t.Fatalf("member %d (%s) task = %s/%s/%s, handoffs=%v", i, member.Agent, tk.State, tk.Assignee, tk.Job.Agent, tk.Job.Handoffs)
		}
	}
	if d.Board.CooldownUntil("codex-2") <= 0 {
		t.Fatal("expected codex-2 to be placed in cooldown after quota error")
	}
	firstTask, err := d.Board.GetTask(res.Group.Members[0].TaskID)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(firstTask.Job.Handoffs, " | ")
	if len(firstTask.Job.Handoffs) == 0 || !strings.Contains(joined, "agy-last") || !strings.Contains(joined, "codex-2") {
		t.Fatalf("expected handoff history through/skipping codex-2 to agy-last, got %v", firstTask.Job.Handoffs)
	}
}

func TestAllCooldownSuspendsAndAutoResumesOnEarliestRelease(t *testing.T) {
	writeJobsOffContract(t, `{}`)
	writeCards(t, `[
		{"id":"agent-a","executor":{"type":"command","command":["sh","-c","cat >/dev/null; echo '429 quota exceeded' >&2; exit 1"],"prompt_mode":"stdin"}},
		{"id":"agent-b","executor":{"type":"command","command":["sh","-c","cat >/dev/null; echo 'B 완료'"],"prompt_mode":"stdin"}}
	]`)
	t.Setenv("A2A_POOL_FILE", filepath.Join(t.TempDir(), "pool.json"))
	d := newTestDispatcher(t, nil)

	// agent-b is in shorter cooldown (5 min) while agent-a hits 30 min cooldown
	shortUntil := float64(time.Now().Add(5*time.Minute).UnixNano()) / 1e9
	if err := d.Board.SetCooldown("agent-b", shortUntil); err != nil {
		t.Fatal(err)
	}
	task := delegateCard(t, d, map[string]any{
		"agent_id": "agent-a", "prompt": "일", "fallback": []any{"agent-b"}, "async": true,
	})
	if task.State != "working" || task.Job.Phase != board.JobSuspended || task.Job.NotBefore <= 0 {
		t.Fatalf("expected suspended job, got %s/%s/not_before=%v", task.State, task.Job.Phase, task.Job.NotBefore)
	}
	// Intentionally cooldown-suspended job must NOT be counted as stale in pool status
	ps, err := d.Board.PoolStatus(nil)
	if err != nil || ps.Stale != 0 {
		t.Fatalf("suspended job counted as stale: %+v (%v)", ps, err)
	}

	// Simulate b1 cooldown expiring while a1 is STILL in cooldown (use 1.5s so b1 is still cooled down when a1 fails)
	shortCards := `[
		{"id":"a1","executor":{"type":"command","command":["sh","-c","cat >/dev/null; echo '429 quota exceeded' >&2; exit 1"],"prompt_mode":"stdin"}},
		{"id":"b1","executor":{"type":"command","command":["sh","-c","cat >/dev/null; echo 'B1 완료'"],"prompt_mode":"stdin"}}
	]`
	writeCards(t, shortCards)
	d2 := newTestDispatcher(t, nil)
	b1Release := time.Now().Add(1500 * time.Millisecond)
	if err := d2.Board.SetCooldown("b1", float64(b1Release.UnixNano())/1e9); err != nil {
		t.Fatal(err)
	}
	task2 := delegateCard(t, d2, map[string]any{
		"agent_id": "a1", "prompt": "일", "fallback": []any{"b1"}, "async": true,
	})
	if task2.State != "working" || task2.Job.Phase != board.JobSuspended {
		t.Fatalf("task2 = %s/%s, want working/suspended", task2.State, task2.Job.Phase)
	}
	if wait := time.Until(b1Release) + 100*time.Millisecond; wait > 0 {
		time.Sleep(wait)
	}
	rep, err := d2.RecoverJobs()
	if err != nil || len(rep.Resumed) != 1 || rep.Resumed[0] != task2.TaskID {
		t.Fatalf("RecoverJobs after b1 cooldown expired = %+v, %v", rep, err)
	}
	d2.Wait()
	done := mustTask(t, d2, task2.TaskID)
	if done.State != "completed" || done.Assignee != "b1" {
		t.Fatalf("after auto-resume = %s/%s, want completed/b1", done.State, done.Assignee)
	}
}

func TestLastSurvivorRecordsUnverifiedQuorumAndNotifiesHuman(t *testing.T) {
	fastNotifyRetry(t)
	writeJobsOffContract(t, `{"judge_agents":["claude"],"notify":{"enabled":true,"states":["failed","input-required"]}}`)
	rec := &recordingNotifier{}
	d := newTestDispatcher(t, newMockPool(t))
	d.Notifier = rec
	// Put claude (the only judge) into cooldown so agy is the last survivor
	if err := d.Board.SetCooldown("claude", float64(time.Now().Add(time.Hour).UnixNano())/1e9); err != nil {
		t.Fatal(err)
	}
	task := delegateAgy(t, d, map[string]any{"prompt": "구현해"})
	d.Wait()
	if task.State != "completed" || !strings.HasPrefix(task.Job.Verdict, judgeSkippedNote) {
		t.Fatalf("task = %s/%q", task.State, task.Job.Verdict)
	}
	lastReply := task.Messages[len(task.Messages)-1].Content
	if !strings.Contains(lastReply, "UNVERIFIED:") || !strings.Contains(lastReply, "정족수") {
		t.Fatalf("expected UNVERIFIED quorum note in reply, got: %q", lastReply)
	}
	evs := rec.snapshot()
	if len(evs) != 1 || evs[0].State != notify.StateInputRequired || !strings.Contains(evs[0].Summary, "정족수") {
		t.Fatalf("expected human alert for quorum shortfall, got: %+v", evs)
	}
}

func TestStaleGhostTasksAreRecoveredOrReaped(t *testing.T) {
	fastNotifyRetry(t)
	poolPath := filepath.Join(t.TempDir(), "pool.json")
	if err := os.WriteFile(poolPath, []byte(`{"stale_after_seconds":120}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_POOL_FILE", poolPath)
	writeCards(t, finisherCard)
	writeJobsOffContract(t, `{"notify":{"enabled":true,"states":["input-required"]}}`)

	rec := &recordingNotifier{}
	boardPath := filepath.Join(t.TempDir(), "board.json")
	d := &Dispatcher{Board: board.New(boardPath), Pool: newMockPool(t), DefaultCwd: t.TempDir(), Notifier: rec}

	// 1. Stale task WITH Job (even with live PID!) -> claimed and recovered via fallback
	staleJobID := seedOrphan(t, d, board.ResumeSession, "", os.Getppid())
	_, _ = d.Board.UpdateTaskJob(staleJobID, nil, func(tk *board.Task) error {
		tk.Job.Fallback = []string{"finisher"}
		return nil
	})
	ageTaskUpdatedAt(t, boardPath, staleJobID, time.Now().Add(-10*time.Minute))

	// 2. Stale task WITHOUT Job -> reaped to input-required and notified
	jobless, err := d.Board.UpsertTask("claude", "codex", "legacy stuck task", "working", "", "")
	if err != nil {
		t.Fatal(err)
	}
	ageTaskUpdatedAt(t, boardPath, jobless.TaskID, time.Now().Add(-10*time.Minute))

	rep, err := d.RecoverJobs()
	if err != nil {
		t.Fatalf("RecoverJobs failed: %v", err)
	}
	d.Wait()
	if len(rep.Resumed) != 1 || rep.Resumed[0] != staleJobID {
		t.Fatalf("stale job not resumed: %+v", rep)
	}
	if len(rep.Interrupted) != 1 || rep.Interrupted[0] != jobless.TaskID {
		t.Fatalf("jobless stale task not reaped: %+v", rep)
	}
	if got := mustTask(t, d, staleJobID); got.State != "completed" || got.Assignee != "finisher" {
		t.Fatalf("stale job outcome = %s/%s, want completed/finisher", got.State, got.Assignee)
	}
	if got := mustTask(t, d, jobless.TaskID); got.State != "input-required" {
		t.Fatalf("jobless stale state = %s, want input-required", got.State)
	}
	if ps, err := d.Board.PoolStatus(nil); err != nil || ps.Stale != 0 {
		t.Fatalf("stale ghost remained in pool: %+v (%v)", ps, err)
	}
	if len(rec.snapshot()) == 0 {
		t.Fatal("expected notification for reaped jobless stale task")
	}
}

func TestCoordinatorReceivesCompletionWhenDelegatorChanges(t *testing.T) {
	writeCards(t, finisherCard)
	writeJobsOffContract(t, `{}`)
	d := newTestDispatcher(t, nil)
	// agy holds the active coordinator lease while claude delegated the task
	eligible := map[string]board.AgentEligibility{
		"agy": {Registered: true, Available: true, CoordinatorCapable: true},
	}
	if _, err := d.Board.ClaimCoordinator("agy", 0, time.Hour, "failover", nil, false, eligible, []string{"agy"}); err != nil {
		t.Fatal(err)
	}
	task := delegateCard(t, d, map[string]any{
		"agent_id": "finisher", "from_agent": "claude", "prompt": "작업",
	})
	if task.State != "completed" {
		t.Fatalf("state = %s, want completed", task.State)
	}
	// Original delegator (claude) gets reply when reconnecting
	claudeInbox, err := d.Board.ReceiveInbox("claude", false, false, 20, false)
	if err != nil || len(claudeInbox.Messages) != 1 || claudeInbox.Messages[0].Intent != "reply" {
		t.Fatalf("claude inbox = %+v, %v", claudeInbox, err)
	}
	// Active coordinator (agy) also receives handoff sync message
	agyInbox, err := d.Board.ReceiveInbox("agy", false, false, 20, false)
	if err != nil || len(agyInbox.Messages) != 1 || agyInbox.Messages[0].Intent != "sync" || agyInbox.Messages[0].TaskID != task.TaskID {
		t.Fatalf("coordinator inbox = %+v, %v", agyInbox, err)
	}
}

func TestTaskStatusMineFilterAndExplicitCancel(t *testing.T) {
	writeCards(t, `[{"id":"sleeper","executor":{"type":"command","command":["sh","-c","cat >/dev/null; sleep 30"],"prompt_mode":"stdin"}}]`)
	writeJobsOffContract(t, `{}`)
	d := newTestDispatcher(t, nil)
	d.Caller = "claude"

	_, _ = d.Board.UpsertTask("claude", "codex", "done one", "completed", "", "")
	_, _ = d.Board.UpsertTask("claude", "agy", "needs human", "input-required", "", "")
	_, _ = d.Board.UpsertTask("codex", "agy", "other creator", "completed", "", "")

	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{
		"agent_id": "sleeper", "prompt": "long task", "async": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	runningID := raw.(CommandDelegateResult).TaskID

	// Filter mine=true
	listRaw, err := d.CallTool(context.Background(), "a2a_task_status", map[string]any{"mine": true})
	if err != nil {
		t.Fatal(err)
	}
	list := listRaw.(TaskListResponse)
	if list.Creator != "claude" || list.Summary == nil ||
		list.Summary.Working != 1 || list.Summary.Completed != 1 || list.Summary.InputRequired != 1 || len(list.Tasks) != 3 {
		t.Fatalf("mine list = %+v (summary=%+v)", list, list.Summary)
	}

	// Explicit cancel immediately stops the running async worker
	cancelDone := make(chan struct{})
	go func() {
		d.Wait()
		close(cancelDone)
	}()
	if _, err := d.CallTool(context.Background(), "a2a_task_status", map[string]any{"task_id": runningID, "state": "canceled"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-cancelDone:
	case <-time.After(5 * time.Second):
		t.Fatal("explicit cancel did not stop active async worker in time")
	}
	if got := mustTask(t, d, runningID); got.State != "canceled" {
		t.Fatalf("canceled task state = %s, want canceled", got.State)
	}
}

func ageTaskUpdatedAt(t *testing.T, boardPath, taskID string, when time.Time) {
	t.Helper()
	raw, err := os.ReadFile(boardPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	tasks, _ := doc["tasks"].([]any)
	for _, entry := range tasks {
		m, _ := entry.(map[string]any)
		if m["task_id"] == taskID {
			m["updated_at"] = float64(when.UnixNano()) / 1e9
		}
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(boardPath, out, 0o600); err != nil {
		t.Fatal(err)
	}
}
