package dispatch

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func worktreeFixture(t *testing.T) (*Dispatcher, string, string) {
	t.Helper()
	ctx := context.Background()
	repo := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = repo
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	run("init")
	if err := os.WriteFile(filepath.Join(repo, "shared.txt"), []byte("base"), 0600); err != nil {
		t.Fatal(err)
	}
	run("add", "shared.txt")
	run("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "base")
	base := run("rev-parse", "HEAD")
	run("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "later")
	if err := os.WriteFile(filepath.Join(repo, "shared.txt"), []byte("dirty source"), 0600); err != nil {
		t.Fatal(err)
	}

	registry := filepath.Join(t.TempDir(), "agents.json")
	t.Setenv("A2A_AGENTS_FILE", registry)
	t.Setenv("A2A_POOL_FILE", filepath.Join(t.TempDir(), "pool.json"))
	data, err := json.Marshal([]map[string]any{{
		"id": "worker", "executor": map[string]any{"type": "command", "command": []string{"sh", "-c", `printf '%s' "$1" > shared.txt; git rev-parse HEAD`, "worker"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(registry, data, 0600); err != nil {
		t.Fatal(err)
	}
	d := newTestDispatcher(t, nil)
	t.Cleanup(d.Close)
	return d, repo, base
}

func TestDelegationWorktreesIsolateParallelTasks(t *testing.T) {
	d, repo, base := worktreeFixture(t)
	var ids []string
	for _, prompt := range []string{"first", "second"} {
		raw, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{
			"agent_id": "worker", "cwd": repo, "worktree_base": base, "prompt": prompt, "async": true,
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, raw.(CommandDelegateResult).TaskID)
	}
	d.asyncWG.Wait()

	paths := map[string]bool{}
	for i, id := range ids {
		task, err := d.Board.GetTask(id)
		if err != nil || task.Worktree == nil || task.Worktree.BaseCommit != base || task.State != "completed" {
			t.Fatalf("task %s = %+v, %v", id, task, err)
		}
		if paths[task.Worktree.Path] {
			t.Fatalf("worktree reused: %s", task.Worktree.Path)
		}
		paths[task.Worktree.Path] = true
		got, err := os.ReadFile(filepath.Join(task.Worktree.Path, "shared.txt"))
		want := []string{"first", "second"}[i]
		if err != nil || !strings.HasPrefix(string(got), want) {
			t.Fatalf("worktree file = %q, %v; want prefix %q", got, err, want)
		}
		commit, err := gitWorktree(context.Background(), task.Worktree.Path, "rev-parse", "HEAD")
		if err != nil || commit != base {
			t.Fatalf("worktree HEAD = %q, %v; want %q", commit, err, base)
		}
	}
	source, err := os.ReadFile(filepath.Join(repo, "shared.txt"))
	if err != nil || string(source) != "dirty source" {
		t.Fatalf("source checkout = %q, %v", source, err)
	}
}

func TestDelegationWorktreeFailureReleasesPool(t *testing.T) {
	d, repo, _ := worktreeFixture(t)
	if _, err := d.CallPool(map[string]any{"action": "set", "max_total": 1}, "user"); err != nil {
		t.Fatal(err)
	}
	root, err := d.Board.WorktreeRoot()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"agent_id": "worker", "cwd": repo, "worktree_base": "HEAD", "prompt": "should not run"}
	if _, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", args); err == nil {
		t.Fatal("worktree setup unexpectedly succeeded")
	}
	tasks, err := d.Board.ListTasks(10)
	if err != nil || len(tasks) != 1 || tasks[0].State != "failed" || tasks[0].Worktree != nil {
		t.Fatalf("tasks = %+v, %v", tasks, err)
	}
	delete(args, "worktree_base")
	if _, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", args); err != nil {
		t.Fatalf("regular delegation failed after worktree failure: %v", err)
	}
}

func TestInvalidWorktreeRevisionDoesNotReserveTask(t *testing.T) {
	d, repo, _ := worktreeFixture(t)
	args := map[string]any{"agent_id": "worker", "cwd": repo, "worktree_base": "--help", "prompt": "test"}
	if _, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", args); err == nil {
		t.Fatal("invalid ref accepted")
	}
	tasks, err := d.Board.ListTasks(10)
	if err != nil || len(tasks) != 0 {
		t.Fatalf("tasks = %+v, %v", tasks, err)
	}
}

func TestNamedCodexSessionResumesInTaskWorktree(t *testing.T) {
	d, repo, base := worktreeFixture(t)
	wrapper := filepath.Join(t.TempDir(), "codex")
	body := `#!/bin/sh
set -eu
printf '%s\n' '{"type":"thread.started","thread_id":"test-thread"}'
printf '{"type":"item.completed","item":{"type":"agent_message","text":"%s"}}\n' "$(pwd -P)"
`
	if err := os.WriteFile(wrapper, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_CODEX_COMMAND", wrapper)
	t.Setenv("A2A_CODEX_AGENT_ID", "")
	args := map[string]any{"cwd": repo, "worktree_base": base, "session_name": "isolated", "prompt": "first"}
	first, err := d.CallTool(context.Background(), "a2a_delegate_to_codex", args)
	if err != nil {
		t.Fatal(err)
	}
	result := first.(CodexDelegateResult)
	task, err := d.Board.GetTask(result.TaskID)
	if err != nil || task.Worktree == nil || task.Worktree.Path != result.Response {
		t.Fatalf("task = %+v, worker dir = %q, error = %v", task, result.Response, err)
	}
	delete(args, "cwd")
	args["prompt"] = "follow-up"
	if _, err := d.CallTool(context.Background(), "a2a_delegate_to_codex", args); err == nil {
		t.Fatal("new worktree accepted for existing session")
	}
	delete(args, "worktree_base")
	second, err := d.CallTool(context.Background(), "a2a_delegate_to_codex", args)
	if err != nil {
		t.Fatal(err)
	}
	if followup := second.(CodexDelegateResult); followup.Response != result.Response || followup.ThreadID != result.ThreadID {
		t.Fatalf("follow-up = %+v, want thread and directory from %+v", followup, result)
	}
}

func TestUnpublishedWorktreeIsRemovedFromGit(t *testing.T) {
	d, repo, base := worktreeFixture(t)
	root, err := d.Board.WorktreeRoot()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := d.createTaskWorktree(ctx, repo, root, "task-missing", base); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected board publish failure, got %v", err)
	}
	listing, err := gitWorktree(ctx, repo, "worktree", "list", "--porcelain", "-z")
	if err != nil || strings.Count(listing, "worktree ") != 1 {
		t.Fatalf("Git still lists the unpublished checkout: %q, %v", listing, err)
	}
	dirs, err := os.ReadDir(root)
	if err != nil || len(dirs) != 0 {
		t.Fatalf("staging directory = %v, %v", dirs, err)
	}
}
