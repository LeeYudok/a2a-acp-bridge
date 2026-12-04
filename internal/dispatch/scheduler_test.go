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
)

func writeWorkerScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatalf("write script %s: %v", name, err)
	}
	return path
}

func registerCommandWorkers(t *testing.T, workers []map[string]any) {
	t.Helper()
	data, err := json.Marshal(workers)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "agents.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_AGENTS_FILE", path)
}

func waitTaskState(t *testing.T, b *board.Board, taskID, want string, timeout time.Duration) board.Task {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		tk, err := b.GetTask(taskID)
		if err == nil && tk.State == want {
			return tk
		}
		time.Sleep(25 * time.Millisecond)
	}
	tk, _ := b.GetTask(taskID)
	t.Fatalf("task %s state = %q, want %q (job=%+v queue=%+v)", taskID, tk.State, want, tk.Job, tk.Queue)
	return tk
}

// 판정 1: 승인된 작업 여러 개와 가용 작업자 두 명. 한 명이 검증을 마치면 사람 입력 없이 즉시 다음 작업 배정 + 범위 완료 보고.
func TestAutoDispatchImmediateCascadeWithTwoWorkers(t *testing.T) {
	writeJobsOffContract(t, `{"require_evidence":false,"prompt_contract":"off"}`)
	t.Setenv("A2A_POOL_FILE", filepath.Join(t.TempDir(), "pool.json"))

	dir := t.TempDir()
	gateA := filepath.Join(dir, "release-a")
	gateB := filepath.Join(dir, "release-b")
	startedA := filepath.Join(dir, "started-a")
	startedB := filepath.Join(dir, "started-b")

	scriptA := writeWorkerScript(t, dir, "worker-a.sh",
		`touch "`+startedA+`"; while [ ! -f "`+gateA+`" ]; do sleep 0.02; done; echo "done-a"`)
	scriptB := writeWorkerScript(t, dir, "worker-b.sh",
		`touch "`+startedB+`"; while [ ! -f "`+gateB+`" ]; do sleep 0.02; done; echo "done-b"`)

	registerCommandWorkers(t, []map[string]any{
		{"id": "worker-a", "family": "workers", "availability": "available", "executor": map[string]any{"type": "command", "command": []string{scriptA}}},
		{"id": "worker-b", "family": "workers", "availability": "available", "executor": map[string]any{"type": "command", "command": []string{scriptB}}},
	})

	d := newTestDispatcher(t, nil)
	ctx := context.Background()

	enqueue := func(title string, prio int) QueueActionResult {
		raw, err := d.CallTool(ctx, "a2a_task_queue", map[string]any{
			"action": "enqueue", "title": title, "prompt": "work " + title,
			"approved": true, "priority": prio, "agents": []string{"worker-a", "worker-b"},
			"verify": "true", "scope": "sprint-108",
		})
		if err != nil {
			t.Fatalf("enqueue %s: %v", title, err)
		}
		return raw.(QueueActionResult)
	}

	r1 := enqueue("T1", 10)
	r2 := enqueue("T2", 10)
	r3 := enqueue("T3", 5)

	if r1.Task.State != "working" || r2.Task.State != "working" {
		t.Fatalf("T1=%s T2=%s, want both working in parallel", r1.Task.State, r2.Task.State)
	}
	if r1.Task.Assignee == r2.Task.Assignee {
		t.Fatalf("T1 and T2 got same assignee %s", r1.Task.Assignee)
	}
	if r3.Task.State != "submitted" || r3.Task.Queue.BlockedReason != board.ReasonPoolFull {
		t.Fatalf("T3 = state:%s blocked:%s, want submitted/pool_full", r3.Task.State, r3.Task.Queue.BlockedReason)
	}

	// Release worker-a so T1 finishes verification; T3 must immediately be assigned to worker-a with zero human input.
	if err := os.WriteFile(gateA, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	t1Done := waitTaskState(t, d.Board, r1.Task.TaskID, "completed", 5*time.Second)
	if !t1Done.Job.Verified {
		t.Fatalf("T1 verified = false, want true")
	}
	t3Done := waitTaskState(t, d.Board, r3.Task.TaskID, "completed", 5*time.Second)
	if t3Done.Assignee != "worker-a" || !t3Done.Job.Verified || t3Done.Queue.DispatchCount != 1 {
		t.Fatalf("T3 = assignee:%s verified:%v dispatch_count:%d", t3Done.Assignee, t3Done.Job.Verified, t3Done.Queue.DispatchCount)
	}

	// Release worker-b to complete the scope and verify automatic completion report.
	if err := os.WriteFile(gateB, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitTaskState(t, d.Board, r2.Task.TaskID, "completed", 5*time.Second)
	d.Wait()

	state, _, err := d.Board.SchedulerStatus()
	if err != nil {
		t.Fatal(err)
	}
	if state.Status != board.ScheduleStatusCompleted || state.Reason != board.ReasonAllCompleted {
		t.Fatalf("scheduler final state = %+v, want completed/all_completed", state)
	}
	inbox, err := d.Board.ReceiveInbox("user", false, false, 20, false)
	if err != nil {
		t.Fatal(err)
	}
	foundReport := false
	for _, msg := range inbox.Messages {
		if strings.Contains(msg.Content, "범위(sprint-108) 작업 완료 보고") && strings.Contains(msg.Content, r3.Task.TaskID) {
			foundReport = true
		}
	}
	if !foundReport {
		t.Fatalf("missing scope completion report in user inbox: %+v", inbox.Messages)
	}
}

// 판정 2-b: 선행 작업 차단·에이전트 쿨다운 중에도 독립 작업은 계속 배정되고, 에이전트 복귀 시 보류 작업이 즉시 시작된다.
func TestAutoDispatchContinuesIndependentWorkWhenDepOrQuotaBlocked(t *testing.T) {
	writeJobsOffContract(t, `{"require_evidence":false,"prompt_contract":"off"}`)
	t.Setenv("A2A_POOL_FILE", filepath.Join(t.TempDir(), "pool.json"))

	dir := t.TempDir()
	okScript := writeWorkerScript(t, dir, "ok.sh", `echo "ok"`)
	failScript := writeWorkerScript(t, dir, "fail.sh", `exit 1`)

	registerCommandWorkers(t, []map[string]any{
		{"id": "worker-ok", "availability": "available", "executor": map[string]any{"type": "command", "command": []string{okScript}}},
		{"id": "worker-fail", "availability": "available", "executor": map[string]any{"type": "command", "command": []string{failScript}}},
		{"id": "worker-quota", "availability": "available", "executor": map[string]any{"type": "command", "command": []string{okScript}}},
	})

	d := newTestDispatcher(t, nil)
	ctx := context.Background()

	// Put worker-quota on cooldown
	if err := d.Board.SetCooldown("worker-quota", float64(time.Now().Add(time.Hour).Unix())); err != nil {
		t.Fatal(err)
	}

	// Failing prerequisite task A
	rA, err := d.CallTool(ctx, "a2a_task_queue", map[string]any{
		"action": "enqueue", "prompt": "failing root", "approved": true,
		"agents": []string{"worker-fail"}, "max_attempts": float64(1), "fallback": "none",
	})
	if err != nil {
		t.Fatal(err)
	}
	idA := rA.(QueueActionResult).Task.TaskID
	waitTaskState(t, d.Board, idA, "failed", 5*time.Second)
	d.Wait()

	// Task B depends on failed A -> blocked
	rB, err := d.CallTool(ctx, "a2a_task_queue", map[string]any{
		"action": "enqueue", "prompt": "blocked child", "approved": true,
		"depends_on": []string{idA}, "agents": []string{"worker-ok"},
	})
	if err != nil {
		t.Fatal(err)
	}
	idB := rB.(QueueActionResult).Task.TaskID
	if got := rB.(QueueActionResult).Task.Queue.BlockedReason; got != board.ReasonDependencyBlocked {
		t.Fatalf("task B blocked_reason = %q, want %q", got, board.ReasonDependencyBlocked)
	}

	// Task C restricted to cooled-down worker-quota -> quota_limited
	rC, err := d.CallTool(ctx, "a2a_task_queue", map[string]any{
		"action": "enqueue", "prompt": "quota task", "approved": true,
		"agents": []string{"worker-quota"},
	})
	if err != nil {
		t.Fatal(err)
	}
	idC := rC.(QueueActionResult).Task.TaskID
	if got := rC.(QueueActionResult).Task.Queue.BlockedReason; got != board.ReasonQuotaLimited {
		t.Fatalf("task C blocked_reason = %q, want %q", got, board.ReasonQuotaLimited)
	}

	// Task D is independent -> still runs immediately on worker-ok despite B & C being blocked!
	rD, err := d.CallTool(ctx, "a2a_task_queue", map[string]any{
		"action": "enqueue", "prompt": "independent task", "approved": true,
		"agents": []string{"worker-ok"},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitTaskState(t, d.Board, rD.(QueueActionResult).Task.TaskID, "completed", 5*time.Second)

	// Agent return for worker-quota immediately dispatches Task C!
	if _, err := d.CallTool(ctx, "a2a_task_queue", map[string]any{"action": "agent_return", "agent_id": "worker-quota"}); err != nil {
		t.Fatal(err)
	}
	waitTaskState(t, d.Board, idC, "completed", 5*time.Second)
	d.Wait()

	// Board snapshot exposes remaining blocked reason for B
	snap, err := d.Board.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snap.Scheduler == nil || snap.Scheduler.BlockedReasons[board.ReasonDependencyBlocked] != 1 {
		t.Fatalf("board snapshot scheduler = %+v, want dependency_blocked=1", snap.Scheduler)
	}
	_ = idB
}
