package dispatch

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/acp/acptest"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// 판정 2-a: 근거 없는 완료 보고는 보완 대상(input-required)으로 남고, 실행 가능한 다른 작업이 즉시 이어진다.
func TestAutoDispatchEvidenceGateLeavesForFollowUpAndContinuesOthers(t *testing.T) {
	writeJobsOffContract(t, `{"require_evidence":true,"prompt_contract":"off"}`)
	t.Setenv("A2A_POOL_FILE", filepath.Join(t.TempDir(), "pool.json"))
	t.Setenv("A2A_AGENTS_FILE", filepath.Join(t.TempDir(), "agents.json"))

	d := newTestDispatcher(t, newMockPool(t))
	ctx := context.Background()

	// Task 1: mock ACP replies without EVIDENCE, max_attempts=1 -> must stop in input-required (NOT completed)
	r1, err := d.CallTool(ctx, "a2a_task_queue", map[string]any{
		"action": "enqueue", "prompt": "근거 없이 완료 보고", "approved": true,
		"priority": 10, "agents": []string{"agy"}, "max_attempts": float64(1), "fallback": "none",
	})
	if err != nil {
		t.Fatalf("enqueue T1: %v", err)
	}
	// Task 2: mock ACP supplies valid EVIDENCE when asked -> must run after T1 frees agy and complete
	r2, err := d.CallTool(ctx, "a2a_task_queue", map[string]any{
		"action": "enqueue", "prompt": "근거 포함 작업 " + acptest.EvidenceOnAsk, "approved": true,
		"priority": 5, "agents": []string{"agy"}, "max_attempts": float64(2), "fallback": "none",
	})
	if err != nil {
		t.Fatalf("enqueue T2: %v", err)
	}

	id1 := r1.(QueueActionResult).Task.TaskID
	id2 := r2.(QueueActionResult).Task.TaskID

	t1 := waitTaskState(t, d.Board, id1, "input-required", 10*time.Second)
	if !strings.Contains(t1.Job.LastError, "EVIDENCE") {
		t.Fatalf("T1 last_error = %q, want EVIDENCE reason", t1.Job.LastError)
	}
	t2 := waitTaskState(t, d.Board, id2, "completed", 10*time.Second)
	if len(t2.Messages) == 0 || t2.Messages[len(t2.Messages)-1].Evidence != board.EvidencePresent {
		t.Fatalf("T2 last message evidence = %+v, want present", t2.Messages)
	}
	d.Wait()
}

// 판정 3: 데몬 재시작과 지휘권 변경 전후에 같은 작업이 한 번만 배정·실행된다.
func TestAutoDispatchNoDuplicateAcrossRestartAndCoordinatorFailover(t *testing.T) {
	writeJobsOffContract(t, `{"require_evidence":false,"prompt_contract":"off"}`)
	t.Setenv("A2A_POOL_FILE", filepath.Join(t.TempDir(), "pool.json"))

	dir := t.TempDir()
	gate := filepath.Join(dir, "go")
	counter := filepath.Join(dir, "runs.log")
	script := writeWorkerScript(t, dir, "once.sh",
		`echo run >> "`+counter+`"; while [ ! -f "`+gate+`" ]; do sleep 0.02; done; echo ok`)
	registerCommandWorkers(t, []map[string]any{
		{"id": "worker-once", "availability": "available", "executor": map[string]any{"type": "command", "command": []string{script}}},
	})

	storePath := filepath.Join(t.TempDir(), "board.json")
	b1 := board.New(storePath)
	d1 := &Dispatcher{Board: b1, DefaultCwd: dir, Caller: "agy"}
	defer d1.Close()

	// Coordinator term 1: agy
	eligible := map[string]board.AgentEligibility{
		"agy":   {Registered: true, Available: true, CoordinatorCapable: true},
		"codex": {Registered: true, Available: true, CoordinatorCapable: true},
	}
	if _, err := b1.ClaimCoordinator("agy", 0, time.Hour, "init", []string{"agy", "codex"}, false, eligible, []string{"agy", "codex"}); err != nil {
		t.Fatal(err)
	}
	res, err := d1.CallTool(context.Background(), "a2a_task_queue", map[string]any{
		"action": "enqueue", "prompt": "run exactly once", "approved": true, "agents": []string{"worker-once"},
	})
	if err != nil {
		t.Fatal(err)
	}
	taskID := res.(QueueActionResult).Task.TaskID
	waitTaskState(t, b1, taskID, "working", 3*time.Second)

	// Coordinator failover: agy -> codex (term 2)
	if _, err := b1.HandoffCoordinator("agy", "codex", 1, "failover", time.Hour); err != nil {
		t.Fatal(err)
	}

	// Simulate restarted daemon (new Dispatcher on same board file) racing concurrently
	b2 := board.New(storePath)
	d2 := &Dispatcher{Board: b2, DefaultCwd: dir, Caller: "codex"}
	defer d2.Close()

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			srep, serr := d2.ScheduleTasks()
			if serr != nil {
				t.Errorf("restarted ScheduleTasks: %v", serr)
				return
			}
			if len(srep.Dispatched) != 0 {
				t.Errorf("duplicate dispatch after restart/failover: %+v", srep.Dispatched)
			}
		}()
	}
	wg.Wait()

	// Release worker and verify single execution
	if err := os.WriteFile(gate, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := waitTaskState(t, b1, taskID, "completed", 5*time.Second)
	d1.Wait()
	d2.Wait()

	raw, err := os.ReadFile(counter)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Fields(string(raw)); len(lines) != 1 || done.Queue.DispatchCount != 1 {
		t.Fatalf("executions = %d, dispatch_count = %d, want 1/1", len(lines), done.Queue.DispatchCount)
	}
}

// 판정 4: 대기 사유 확인(미승인·권한 부족), 승인 즉시 재개, 워크트리 배정, 주기 감시 자동 배정.
func TestAutoDispatchApprovalPermissionWorktreeAndPeriodicWatch(t *testing.T) {
	writeJobsOffContract(t, `{"require_evidence":false,"prompt_contract":"off"}`)
	t.Setenv("A2A_POOL_FILE", filepath.Join(t.TempDir(), "pool.json"))
	t.Setenv("A2A_ALLOW_YOLO", "")

	repo := initTestGitRepo(t)
	script := writeWorkerScript(t, t.TempDir(), "pwd.sh", `pwd`)
	registerCommandWorkers(t, []map[string]any{
		{"id": "worker-wt", "availability": "available", "executor": map[string]any{"type": "command", "command": []string{script}}},
	})

	d := newTestDispatcher(t, nil)
	d.DefaultCwd = repo
	ctx := context.Background()

	// 1. Unapproved task with worktree_base -> blocked awaiting_approval
	rUn, err := d.CallTool(ctx, "a2a_task_queue", map[string]any{
		"action": "enqueue", "prompt": "need approval", "approved": false,
		"agents": []string{"worker-wt"}, "worktree_base": "HEAD", "issue_ref": "#108",
	})
	if err != nil {
		t.Fatal(err)
	}
	unTask := rUn.(QueueActionResult).Task
	if unTask.State != "submitted" || unTask.Queue.BlockedReason != board.ReasonAwaitingApproval {
		t.Fatalf("unapproved = state:%s reason:%s, want submitted/awaiting_approval", unTask.State, unTask.Queue.BlockedReason)
	}

	// 2. Permission denied (codex danger-full-access without A2A_ALLOW_YOLO)
	rPerm, err := d.CallTool(ctx, "a2a_task_queue", map[string]any{
		"action": "enqueue", "prompt": "yolo task", "approved": true,
		"agents": []string{"codex"}, "sandbox": "danger-full-access",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := rPerm.(QueueActionResult).Task.Queue.BlockedReason; got != board.ReasonPermissionDenied {
		t.Fatalf("permission task blocked_reason = %q, want %q", got, board.ReasonPermissionDenied)
	}

	// 3. Approve unTask -> immediately dispatched with dedicated git worktree!
	if _, err := d.CallTool(ctx, "a2a_task_queue", map[string]any{
		"action": "approve", "task_id": unTask.TaskID, "from_agent": "user",
	}); err != nil {
		t.Fatal(err)
	}
	doneWT := waitTaskState(t, d.Board, unTask.TaskID, "completed", 10*time.Second)
	if doneWT.Worktree == nil || doneWT.Worktree.BaseCommit == "" || doneWT.Worktree.Path == "" {
		t.Fatalf("expected dedicated worktree recorded on task, got %+v", doneWT.Worktree)
	}
	d.Wait()

	// 4. Missed-event fallback: enqueue directly on board without triggering scheduler; WatchJobs periodic tick picks it up!
	ext, err := d.Board.EnqueueTask("user", "external", board.TaskQueue{
		Prompt: "periodic pickup", Approved: true, Agents: []string{"worker-wt"}, Cwd: repo,
	})
	if err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithCancel(context.Background())
	doneWatch := make(chan struct{})
	go func() {
		defer close(doneWatch)
		d.WatchJobs(wctx, 20*time.Millisecond, nil)
	}()
	waitTaskState(t, d.Board, ext.TaskID, "completed", 5*time.Second)
	cancel()
	<-doneWatch
	d.Wait()
}

func initTestGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "init")
	return dir
}
