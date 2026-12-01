package acp

import (
	"context"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/acp/acptest"
)

func TestIdleTTLProtectsBorrowedWorkerAndReapsAfterRelease(t *testing.T) {
	pool := NewSessionPool(acptest.Command(t))
	t.Cleanup(pool.CloseAll)
	const ttl = 20 * time.Millisecond
	pool.SetIdleTTL(ttl)

	worker, _, err := pool.acquireWorker(context.Background(), t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * ttl)
	pool.ReleaseSession(worker.sessionID, true)
	if !worker.isAlive() {
		t.Fatal("pool killed a borrowed worker")
	}
	pool.releaseWorker(worker)

	deadline := time.Now().Add(3 * time.Second)
	for worker.isAlive() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if worker.isAlive() || len(pool.Snapshots()) != 0 {
		t.Fatal("pool retained a worker past its idle TTL")
	}
}

func TestIdleTTLCanBeDisabled(t *testing.T) {
	pool := NewSessionPool(acptest.Command(t))
	t.Cleanup(pool.CloseAll)
	pool.SetIdleTTL(20 * time.Millisecond)
	pool.SetIdleTTL(0)
	if _, err := pool.Prompt(context.Background(), t.TempDir(), "finish", ""); err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)
	if got := len(pool.Snapshots()); got != 1 {
		t.Fatalf("workers = %d with TTL disabled, want 1", got)
	}
}
