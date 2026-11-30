package turnwatch

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestCanceledCommandStopsToolSubprocess(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(dir, "allow-write"), nil, 0o600) })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", `
		( : > tool-ready
		  while [ ! -f allow-write ]; do sleep 0.05; done
		  : > late-write
		) </dev/null >/dev/null 2>&1 &
		wait
	`)
	cmd.Dir = dir
	IsolateCommand(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	limit := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "tool-ready")); err == nil {
			break
		}
		if time.Now().After(limit) {
			t.Fatal("tool subprocess did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-waited:
		if err == nil {
			t.Fatal("canceled command exited successfully")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled command did not exit")
	}
	if err := os.WriteFile(filepath.Join(dir, "allow-write"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "late-write")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("tool subprocess could still write: %v", err)
	}
}
