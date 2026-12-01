package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanupMergedWorktreesSelectsOnlyCleanPublishedCheckouts(t *testing.T) {
	d, repo, base := worktreeFixture(t)
	ctx := context.Background()
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := gitWorktree(ctx, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	remote := t.TempDir()
	run(remote, "init", "--bare")
	run(repo, "remote", "add", "origin", remote)
	run(repo, "add", "shared.txt")
	run(repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "publish changes")
	main := run(repo, "rev-parse", "HEAD")
	run(repo, "push", "origin", "HEAD:refs/heads/main")
	root, err := d.Board.WorktreeRoot()
	if err != nil {
		t.Fatal(err)
	}

	type candidate struct {
		id, path, reason string
		removed          bool
	}
	var candidates []candidate
	for _, tc := range []struct {
		name, state, ref, change, reason string
		removed                          bool
	}{
		{name: "published", state: "completed", ref: main, removed: true},
		{name: "unpublished", state: "completed", ref: base, change: "commit", reason: "not on origin/main"},
		{name: "settlement", state: "failed", ref: main, change: ".dok3-settlement-task-worker.md", reason: "untracked changes"},
		{name: "modified", state: "completed", ref: main, change: "shared.txt", reason: "unstaged"},
		{name: "unchanged", state: "completed", ref: base, reason: "no task commit"},
		{name: "active", state: "working", ref: main},
	} {
		task, err := d.Board.UpsertTask("user", "worker", tc.name, tc.state, "", "")
		if err != nil {
			t.Fatal(err)
		}
		wt, err := d.createTaskWorktree(ctx, repo, root, task.TaskID, base)
		if err != nil {
			t.Fatal(err)
		}
		run(wt.Path, "checkout", "--detach", tc.ref)
		switch tc.change {
		case "commit":
			run(wt.Path, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "unpublished")
		case "":
		default:
			if err := os.WriteFile(filepath.Join(wt.Path, tc.change), []byte(tc.name), 0600); err != nil {
				t.Fatal(err)
			}
		}
		candidates = append(candidates, candidate{task.TaskID, wt.Path, tc.reason, tc.removed})
	}

	results, err := d.CleanupMergedWorktrees(ctx)
	if err != nil || len(results) != len(candidates)-1 {
		t.Fatalf("cleanup results = %+v, %v", results, err)
	}
	byTask := make(map[string]MergedCleanupResult)
	for _, result := range results {
		byTask[result.TaskID] = result
	}
	for _, c := range candidates {
		result := byTask[c.id]
		if result.Cleaned != c.removed || !strings.Contains(result.Reason, c.reason) {
			t.Errorf("task %s result = %+v, want removed=%t reason containing %q", c.id, result, c.removed, c.reason)
		}
		_, err := os.Stat(c.path)
		task := mustTask(t, d, c.id)
		if c.removed {
			if !os.IsNotExist(err) || task.Worktree.Path != "" || task.Worktree.PublishedCommit != main {
				t.Errorf("removed task %s has inconsistent state: %v, %+v", c.id, err, task.Worktree)
			}
		} else if err != nil || task.Worktree.Path != c.path {
			t.Errorf("skipped task %s lost checkout: %v, %+v", c.id, err, task.Worktree)
		}
	}
}
