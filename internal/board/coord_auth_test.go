package board

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestAssignAndTwoStepHandoffPreventReplayAndDuplicateAccept(t *testing.T) {
	b := New(filepath.Join(t.TempDir(), "board.json"))

	if _, err := b.AssignCoordinator("codex", "codex", "self", time.Minute, nil); !errors.Is(err, ErrCoordForbidden) {
		t.Fatalf("non-user assign err = %v, want ErrCoordForbidden", err)
	}
	lease, err := b.AssignCoordinator("user", "codex", "explicit user order", time.Minute, nil)
	if err != nil || lease.Leader != "codex" || lease.Term != 1 || lease.AssignedBy != "user" {
		t.Fatalf("user assign = %+v, %v", lease, err)
	}

	// Non-leader cannot propose handoff.
	if _, err := b.ProposeHandoff("agy", "claude", 1, "spoof", time.Minute, time.Minute); !errors.Is(err, ErrNotCoordinator) {
		t.Fatalf("non-leader propose err = %v, want ErrNotCoordinator", err)
	}
	// Leader proposes handoff to agy at term 1; leadership stays codex until accepted.
	proposed, err := b.ProposeHandoff("codex", "agy", 1, "shift handoff", time.Minute, time.Minute)
	if err != nil || proposed.Leader != "codex" || proposed.Term != 1 || proposed.PendingHandoff == nil || proposed.PendingHandoff.ToAgent != "agy" {
		t.Fatalf("propose handoff = %+v, %v", proposed, err)
	}

	// Wrong recipient or stale term cannot accept.
	if _, err := b.AcceptHandoff("claude", 1); !errors.Is(err, ErrNotHandoffTarget) {
		t.Fatalf("wrong target accept err = %v, want ErrNotHandoffTarget", err)
	}
	if _, err := b.AcceptHandoff("agy", 0); !errors.Is(err, ErrTermMismatch) {
		t.Fatalf("stale term accept err = %v, want ErrTermMismatch", err)
	}

	// Concurrent duplicate accept commits exactly once.
	var wg sync.WaitGroup
	successes := 0
	var mu sync.Mutex
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := b.AcceptHandoff("agy", 1); err == nil {
				mu.Lock()
				successes++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if successes != 1 {
		t.Fatalf("concurrent AcceptHandoff successes = %d, want 1", successes)
	}
	cur, err := b.GetCoordinator()
	if err != nil || cur.Leader != "agy" || cur.Term != 2 || cur.PendingHandoff != nil || cur.AssignedBy != "codex" {
		t.Fatalf("post-accept lease = %+v, %v", cur, err)
	}
	// Replaying old term after commit fails.
	if _, err := b.AcceptHandoff("agy", 1); !errors.Is(err, ErrTermMismatch) {
		t.Fatalf("replay accept err = %v, want ErrTermMismatch", err)
	}
}

func TestDeputyAndSuccessionPriorityOnAbsence(t *testing.T) {
	b := New(filepath.Join(t.TempDir(), "board.json"))

	if _, err := b.SetSuccessionOrder("codex", []string{"claude", "agy"}); !errors.Is(err, ErrCoordForbidden) {
		t.Fatalf("non-user succession err = %v, want ErrCoordForbidden", err)
	}
	if _, err := b.SetSuccessionOrder("user", []string{"claude", "pi"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.SetDeputy("user", "agy", 0); err != nil {
		t.Fatal(err)
	}
	cur, err := b.GetCoordinator()
	if err != nil || CoordinatorStatus(cur, time.Now()) != "vacant" {
		t.Fatalf("vacant status = %q, lease=%+v, err=%v", CoordinatorStatus(cur, time.Now()), cur, err)
	}

	// Assign active lease to codex first.
	lease, err := b.AssignCoordinator("user", "codex", "start", time.Minute, nil)
	if err != nil || lease.Term != 1 || lease.Deputy != "agy" {
		t.Fatalf("assign preserving deputy = %+v, %v", lease, err)
	}
	// Non-leader cannot change deputy.
	if _, err := b.SetDeputy("claude", "claude", 1); !errors.Is(err, ErrNotCoordinator) {
		t.Fatalf("non-leader deputy err = %v, want ErrNotCoordinator", err)
	}
	// While active, succession is denied.
	if _, err := b.SucceedCoordinator("agy", 1, time.Minute, "absent", func(string) bool { return true }); !errors.Is(err, ErrLeaseActive) {
		t.Fatalf("active lease succeed err = %v, want ErrLeaseActive", err)
	}

	// Expire lease cleanly and test #105 priority succession.
	if _, err := b.AssignCoordinator("user", "codex", "short", 100*time.Millisecond, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)

	// When deputy (agy) is eligible, claude cannot jump ahead.
	if _, err := b.SucceedCoordinator("claude", 2, time.Minute, "absent", func(string) bool { return true }); !errors.Is(err, ErrCoordForbidden) {
		t.Fatalf("lower-priority succeed err = %v, want ErrCoordForbidden", err)
	}
	// When deputy is unavailable, first eligible in succession order (claude) succeeds.
	succeeded, err := b.SucceedCoordinator("claude", 2, time.Minute, "deputy unavailable", func(id string) bool {
		return id != "agy"
	})
	if err != nil || succeeded.Leader != "claude" || succeeded.Term != 3 || succeeded.AssignedBy != "succession" {
		t.Fatalf("succession lease = %+v, %v", succeeded, err)
	}
}
