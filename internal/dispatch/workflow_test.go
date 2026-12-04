package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGroupPinsCommitAndPersistsWorkerOutcomes(t *testing.T) {
	d, repo, base := worktreeFixture(t)
	registry := filepath.Join(t.TempDir(), "agents.json")
	t.Setenv("A2A_AGENTS_FILE", registry)
	t.Setenv("DOK3_TEST_GROUP_BARRIER", t.TempDir())
	const cards = `[
		{"id":"pass","executor":{"type":"command","command":["sh","-c","touch \"$DOK3_TEST_GROUP_BARRIER/pass\"; while [ ! -f \"$DOK3_TEST_GROUP_BARRIER/fail\" ]; do sleep 0.05; done; git rev-parse HEAD"],"prompt_mode":"stdin"}},
		{"id":"fail","executor":{"type":"command","command":["sh","-c","touch \"$DOK3_TEST_GROUP_BARRIER/fail\"; while [ ! -f \"$DOK3_TEST_GROUP_BARRIER/pass\" ]; do sleep 0.05; done; exit 21"],"prompt_mode":"stdin"}}
	]`
	if err := os.WriteFile(registry, []byte(cards), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := d.CallTool(ctx, "a2a_delegate_group", map[string]any{
		"agents": []any{"pass", "fail"}, "cwd": repo, "worktree_base": base, "prompt": "compare",
	})
	if err != nil {
		t.Fatal(err)
	}
	result := raw.(GroupResult)
	raw, err = d.CallTool(ctx, "a2a_group_status", map[string]any{"group_id": result.Group.ID})
	if err != nil {
		t.Fatal(err)
	}
	got := raw.(GroupResult)
	members := got.Group.Members
	if got.Group.BaseCommit != base || len(members) != 2 || len(got.Tasks) != 2 ||
		!members[0].Done || members[0].Error != "" || !members[1].Done || !strings.Contains(members[1].Error, "exit status 21") ||
		members[0].TaskID == members[1].TaskID {
		t.Fatalf("group = %+v", got)
	}
	paths := map[string]bool{}
	for _, task := range got.Tasks {
		if task.Worktree == nil || task.Worktree.BaseCommit != base || task.GroupID != got.Group.ID {
			t.Fatalf("unlinked task: %+v", task)
		}
		paths[task.Worktree.Path] = true
	}
	if len(paths) != 2 {
		t.Fatal("workers shared a checkout")
	}
}

func TestCheckpointRestoresFilesWithoutChangingSource(t *testing.T) {
	d, repo, base := worktreeFixture(t)
	ctx := context.Background()
	raw, err := d.CallTool(ctx, "a2a_delegate_to_agent", map[string]any{
		"agent_id": "worker", "cwd": repo, "worktree_base": base, "prompt": "checkpointed",
	})
	if err != nil {
		t.Fatal(err)
	}
	source, err := d.Board.GetTask(raw.(CommandDelegateResult).TaskID)
	if err != nil {
		t.Fatal(err)
	}
	// 작업자가 쓴 shared.txt 는 "프롬프트\n\n---\n<계약 부속서>" 형태다(#98). 접두어로 비교한다.
	const workerShared = "checkpointed"
	checkShared := func(t *testing.T, got []byte) {
		t.Helper()
		if !strings.HasPrefix(string(got), workerShared) {
			t.Errorf("shared.txt = %q, want prefix %q", got, workerShared)
		}
	}
	path := source.Worktree.Path
	files := map[string]string{"new.txt": "untracked", ".gitignore": "ignored.txt\n", "ignored.txt": "skip"}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(path, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	before, err := gitWorktree(ctx, path, "status", "--porcelain")
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := d.Board.TryLockWorktree(path)
	if err != nil {
		t.Fatal(err)
	}
	_, busyErr := d.callCheckpoint(ctx, map[string]any{"task_id": source.TaskID})
	unlock()
	if busyErr == nil || !strings.Contains(busyErr.Error(), "checkout is busy") {
		t.Fatalf("checkpoint ignored the checkout lock: %v", busyErr)
	}
	checkpoint, err := d.callCheckpoint(ctx, map[string]any{"task_id": source.TaskID})
	if err != nil {
		t.Fatal(err)
	}
	after, err := gitWorktree(ctx, path, "status", "--porcelain")
	if err != nil || before != after || !strings.Contains(after, " M shared.txt") && !strings.Contains(after, "M shared.txt") {
		t.Fatalf("checkpoint changed original index: %q -> %q, %v", before, after, err)
	}
	if err := os.WriteFile(filepath.Join(path, "shared.txt"), []byte("later"), 0600); err != nil {
		t.Fatal(err)
	}
	restored, err := d.callRestoreCheckpoint(ctx, map[string]any{"task_id": source.TaskID, "commit": checkpoint.Commit})
	if err != nil {
		t.Fatal(err)
	}
	if restored.State != "completed" || restored.Worktree == nil || restored.Worktree.Path == path {
		t.Fatalf("restored task = %+v", restored)
	}
	for name, want := range map[string]string{"new.txt": "untracked"} {
		b, err := os.ReadFile(filepath.Join(restored.Worktree.Path, name))
		if err != nil || string(b) != want {
			t.Errorf("%s = %q, %v, want %q", name, b, err, want)
		}
	}
	if b, err := os.ReadFile(filepath.Join(restored.Worktree.Path, "shared.txt")); err != nil {
		t.Errorf("shared.txt = %q, %v", b, err)
	} else {
		checkShared(t, b)
	}
	if _, err := os.Stat(filepath.Join(restored.Worktree.Path, "ignored.txt")); !os.IsNotExist(err) {
		t.Fatalf("ignored file was restored: %v", err)
	}
}
