package board

import (
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

func TestQueuePriorityDependenciesAndApproval(t *testing.T) {
	b := New(filepath.Join(t.TempDir(), "board.json"))
	t.Setenv("A2A_POOL_FILE", filepath.Join(t.TempDir(), "pool.json"))

	tLow, err := b.EnqueueTask("user", "low", TaskQueue{Prompt: "low work", Approved: true, Priority: 1, Scope: "s1"})
	if err != nil {
		t.Fatalf("EnqueueTask low: %v", err)
	}
	tHigh, err := b.EnqueueTask("user", "high", TaskQueue{Prompt: "high work", Approved: true, Priority: 10, Scope: "s1"})
	if err != nil {
		t.Fatalf("EnqueueTask high: %v", err)
	}
	tDep, err := b.EnqueueTask("user", "dep", TaskQueue{Prompt: "dep work", Approved: true, Priority: 50, DependsOn: []string{tHigh.TaskID}, Scope: "s1"})
	if err != nil {
		t.Fatalf("EnqueueTask dep: %v", err)
	}
	tUnapproved, err := b.EnqueueTask("user", "unapproved", TaskQueue{Prompt: "wait approval", Approved: false, Priority: 100, Scope: "s1"})
	if err != nil {
		t.Fatalf("EnqueueTask unapproved: %v", err)
	}

	var order []string
	res, err := b.ClaimQueuedTasks(QueueClaimRequest{
		Runner: "r1", PID: 1, Actor: "agy", Families: map[string]string{"w1": "w1", "w2": "w2"},
	}, func(task Task, eval *QueueEvalContext) (QueueAssignment, string, string) {
		order = append(order, task.TaskID)
		for _, id := range []string{"w1", "w2"} {
			if !eval.IsBusy(id) && eval.HasSlot(id) {
				return QueueAssignment{Agent: id, Job: TaskJob{Prompt: task.Queue.Prompt}}, "", ""
			}
		}
		return QueueAssignment{}, ReasonPoolFull, "슬롯 부족"
	})
	if err != nil {
		t.Fatalf("ClaimQueuedTasks: %v", err)
	}
	if len(res.Claimed) != 2 || order[0] != tHigh.TaskID || order[1] != tLow.TaskID {
		t.Fatalf("claimed order = %v, want [%s %s]", order, tHigh.TaskID, tLow.TaskID)
	}

	depState, err := b.GetTask(tDep.TaskID)
	if err != nil || depState.Queue.BlockedReason != ReasonWaitingDependency {
		t.Fatalf("dep blocked_reason = %q, want %q (err=%v)", depState.Queue.BlockedReason, ReasonWaitingDependency, err)
	}
	unState, err := b.GetTask(tUnapproved.TaskID)
	if err != nil || unState.Queue.BlockedReason != ReasonAwaitingApproval {
		t.Fatalf("unapproved blocked_reason = %q, want %q (err=%v)", unState.Queue.BlockedReason, ReasonAwaitingApproval, err)
	}

	// Approve unapproved task
	approved, err := b.ApproveTask(tUnapproved.TaskID, "user")
	if err != nil || !approved.Queue.Approved || approved.Queue.ApprovedBy != "user" {
		t.Fatalf("ApproveTask = %+v, err=%v", approved.Queue, err)
	}
	// Approving already-running task fails with ErrTaskNotQueued
	if _, err := b.ApproveTask(tHigh.TaskID, "user"); !errors.Is(err, ErrTaskNotQueued) {
		t.Fatalf("ApproveTask on working = %v, want ErrTaskNotQueued", err)
	}
}

func TestQueueRejectsCyclicDependencyAndNonQueueApproval(t *testing.T) {
	b := New(filepath.Join(t.TempDir(), "board.json"))
	plain, err := b.UpsertTask("user", "agy", "plain", "submitted", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.ApproveTask(plain.TaskID, "user"); !errors.Is(err, ErrNoQueue) {
		t.Fatalf("ApproveTask non-queue = %v, want ErrNoQueue", err)
	}
	// Self-cycle via validateNoCycle
	if err := validateNoCycle("task-a", []string{"task-a"}, nil); !errors.Is(err, ErrCyclicDependency) {
		t.Fatalf("self cycle = %v, want ErrCyclicDependency", err)
	}
	// Indirect cycle A -> B -> A
	tasks := []Task{
		{TaskID: "task-a", Queue: &TaskQueue{DependsOn: []string{"task-b"}}},
	}
	if err := validateNoCycle("task-b", []string{"task-a"}, tasks); !errors.Is(err, ErrCyclicDependency) {
		t.Fatalf("indirect cycle = %v, want ErrCyclicDependency", err)
	}
}

func TestClaimQueuedTasksConcurrentNoDuplicate(t *testing.T) {
	b := New(filepath.Join(t.TempDir(), "board.json"))
	t.Setenv("A2A_POOL_FILE", filepath.Join(t.TempDir(), "pool.json"))

	task, err := b.EnqueueTask("user", "single", TaskQueue{Prompt: "run once", Approved: true})
	if err != nil {
		t.Fatal(err)
	}

	var totalClaimed atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			res, err := b.ClaimQueuedTasks(QueueClaimRequest{
				Runner: "runner", PID: id + 1, Actor: "agy", Families: map[string]string{"w1": "w1"},
			}, func(tk Task, eval *QueueEvalContext) (QueueAssignment, string, string) {
				if !eval.IsBusy("w1") {
					return QueueAssignment{Agent: "w1", Job: TaskJob{Prompt: tk.Queue.Prompt}}, "", ""
				}
				return QueueAssignment{}, ReasonPoolFull, "busy"
			})
			if err != nil {
				t.Errorf("worker %d claim err: %v", id, err)
				return
			}
			totalClaimed.Add(int32(len(res.Claimed)))
		}(i)
	}
	wg.Wait()

	if got := totalClaimed.Load(); got != 1 {
		t.Fatalf("totalClaimed = %d, want 1", got)
	}
	saved, err := b.GetTask(task.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Queue.DispatchCount != 1 || saved.State != "working" {
		t.Fatalf("saved task = state:%s dispatch_count:%d, want working/1", saved.State, saved.Queue.DispatchCount)
	}
}
