package board

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCancelledWriteLeavesCommittedBoardState(t *testing.T) {
	for _, name := range []string{"message", "role"} {
		t.Run(name, func(t *testing.T) {
			b := New(filepath.Join(t.TempDir(), "board.json"))
			path := b.path
			write := func(ctx context.Context, value string) error {
				_, err := b.SendMessageContext(ctx, "codex", "claude", value, "chat", "")
				return err
			}
			if name == "role" {
				path = b.rolesPath()
				write = func(ctx context.Context, value string) error {
					_, err := b.SetAgentRoleContext(ctx, "user", "codex", value)
					return err
				}
			}
			assertCancelledCommit(t, path, write)
		})
	}
}

func assertCancelledCommit(t *testing.T, path string, write func(context.Context, string) error) {
	t.Helper()
	if err := write(context.Background(), "committed"); err != nil {
		t.Fatal(err)
	}
	committed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cancelBeforeCommit := &stagedWriteContext{Context: ctx, cancel: cancel, path: path, t: t}
	if err := write(cancelBeforeCommit, "cancelled"); !errors.Is(err, context.Canceled) {
		t.Fatalf("write error = %v, want context.Canceled", err)
	}
	if !cancelBeforeCommit.staged {
		t.Fatal("the write was cancelled before it reached the commit boundary")
	}
	persisted, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(persisted, committed) {
		t.Fatalf("committed file changed after cancellation: read err = %v", err)
	}
	if paths := stagedJSONPaths(t, path); len(paths) != 0 {
		t.Fatalf("temporary files were left after cancellation: %v", paths)
	}
}

type stagedWriteContext struct {
	context.Context
	cancel context.CancelFunc
	path   string
	t      *testing.T
	staged bool
}

// Err cancels when the new state has already been written to a temporary file.
// This exercises the last check before rename without relying on goroutine timing.
func (c *stagedWriteContext) Err() error {
	paths := stagedJSONPaths(c.t, c.path)
	if len(paths) == 1 {
		data, err := os.ReadFile(paths[0])
		if err != nil || !json.Valid(data) || !bytes.Contains(data, []byte("cancelled")) {
			c.t.Fatalf("expected staged new state before cancel: read err = %v", err)
		}
		c.staged = true
		c.cancel()
	}
	return c.Context.Err()
}

func stagedJSONPaths(t *testing.T, path string) []string {
	t.Helper()
	paths, err := filepath.Glob(path + ".tmp.*")
	if err != nil {
		t.Fatal(err)
	}
	return paths
}
