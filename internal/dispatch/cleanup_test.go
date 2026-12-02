package dispatch

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanupVerifiesPublicationAndKeepsCheckpoint(t *testing.T) {
	d, repo, base := worktreeFixture(t)
	ctx := context.Background()
	remote := t.TempDir()
	if output, err := exec.Command("git", "init", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("init origin: %v: %s", err, output)
	}
	run := func(args ...string) string {
		t.Helper()
		out, err := gitWorktree(ctx, repo, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	run("remote", "add", "origin", remote)
	run("push", "origin", "HEAD:refs/heads/main")

	raw, err := d.CallTool(ctx, "a2a_delegate_to_agent", map[string]any{
		"agent_id": "worker", "cwd": repo, "worktree_base": base, "prompt": "published content",
	})
	if err != nil {
		t.Fatal(err)
	}
	id := raw.(CommandDelegateResult).TaskID
	task, err := d.Board.GetTask(id)
	if err != nil {
		t.Fatal(err)
	}
	checkout := task.Worktree.Path
	if err := os.WriteFile(filepath.Join(checkout, "new.txt"), []byte("new content"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Board.UpsertSession("published-session", "worker", "test-session", checkout, "", ""); err != nil {
		t.Fatal(err)
	}
	checkpoint, err := d.callCheckpoint(ctx, map[string]any{"task_id": id})
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"task_id": id, "published_commit": checkpoint.Commit}
	if _, err := d.callCleanupWorktree(ctx, args); err == nil || !strings.Contains(err.Error(), "not on origin/main") {
		t.Fatalf("cleanup accepted unpublished commit: %v", err)
	}
	args["published_commit"] = run("rev-parse", "HEAD")
	if _, err := d.callCleanupWorktree(ctx, args); err == nil || !strings.Contains(err.Error(), "changes not present") {
		t.Fatalf("cleanup accepted unmerged files: %v", err)
	}
	checkoutShared, err0 := os.ReadFile(filepath.Join(checkout, "shared.txt"))
	if err0 != nil {
		t.Fatal(err0)
	}
	// 작업자가 shared.txt 에 프롬프트+계약 부속서를 남기므로(#98) 워크트리 내용을 그대로 퍼블리시한다.
	for name, body := range map[string][]byte{"shared.txt": checkoutShared, "new.txt": []byte("new content")} {
		if err := os.WriteFile(filepath.Join(repo, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run("add", "shared.txt", "new.txt")
	run("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "publish task")
	run("push", "origin", "HEAD:refs/heads/main")
	args["published_commit"] = run("rev-parse", "HEAD")
	if _, err := gitWorktree(ctx, checkout, "update-index", "--assume-unchanged", "shared.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.callCleanupWorktree(ctx, args); err == nil || !strings.Contains(err.Error(), "assume-unchanged") {
		t.Fatalf("cleanup accepted a hidden-index entry: %v", err)
	}
	if _, err := gitWorktree(ctx, checkout, "update-index", "--no-assume-unchanged", "shared.txt"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		result, err := d.callCleanupWorktree(ctx, args)
		if err != nil || !result.Cleaned {
			t.Fatalf("cleanup %d = %+v, %v", i+1, result, err)
		}
	}
	if _, err := os.Stat(checkout); !os.IsNotExist(err) {
		t.Fatalf("checkout still present: %v", err)
	}
	sessions, err := d.Board.ListSessions(true)
	if err != nil || len(sessions) != 1 || !sessions[0].Closed {
		t.Fatalf("checkout session was left open: %+v, %v", sessions, err)
	}
	restored, err := d.callRestoreCheckpoint(ctx, map[string]any{"task_id": id, "commit": checkpoint.Commit})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(restored.Worktree.Path, "new.txt"))
	if err != nil || string(data) != "new content" {
		t.Fatalf("restored file = %q, %v", data, err)
	}
}
