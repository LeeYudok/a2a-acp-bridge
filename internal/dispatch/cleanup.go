package dispatch

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

type CleanupResult struct {
	TaskID          string `json:"task_id"`
	PublishedCommit string `json:"published_commit"`
	Cleaned         bool   `json:"cleaned"`
}

func (d *Dispatcher) callCleanupWorktree(ctx context.Context, args map[string]any) (CleanupResult, error) {
	id := strArg(args, "task_id", "")
	published := strArg(args, "published_commit", "")
	if _, err := hex.DecodeString(published); (len(published) != 40 && len(published) != 64) || err != nil {
		return CleanupResult{}, fmt.Errorf("published_commit must be a full Git object ID")
	}
	task, err := d.Board.GetTask(id)
	if err != nil {
		return CleanupResult{}, err
	}
	if !finishedCheckout(task) {
		return CleanupResult{}, fmt.Errorf("task %q must have a finished worktree", id)
	}
	result := CleanupResult{TaskID: id, PublishedCommit: published, Cleaned: true}
	if task.Worktree.Path == "" && task.Worktree.PublishedCommit == published {
		return result, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := d.cleanupWorktree(ctx, task, published); err != nil {
		return CleanupResult{}, err
	}
	return result, nil
}

func finishedCheckout(task board.Task) bool {
	return task.Worktree != nil && (task.State == "completed" || task.State == "failed" || task.State == "canceled")
}

func (d *Dispatcher) cleanupWorktree(ctx context.Context, task board.Task, published string) error {
	wt := *task.Worktree
	bulk := published == ""
	if wt.Path == "" {
		return fmt.Errorf("task %q already cleaned at %s", task.TaskID, wt.PublishedCommit)
	}
	if _, err := os.Stat(wt.Path); os.IsNotExist(err) && wt.GitDir != "" &&
		wt.PublishedCommit != "" && (bulk || wt.PublishedCommit == published) {
		wt.Path = ""
		return d.Board.SetTaskWorktree(task.TaskID, wt)
	}
	release, err := d.Board.TryLockWorktree(wt.Path)
	if err != nil {
		return fmt.Errorf("checkout is busy: %w", err)
	}
	defer release()
	if bulk {
		published, err = checkoutCommit(ctx, wt)
		if err != nil {
			return err
		}
	}
	gitDir, err := gitWorktree(ctx, wt.Path, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	main, err := publishedMain(ctx, wt.Path, published)
	if err != nil {
		return err
	}
	dirty, err := verifyRemovableCheckout(ctx, wt.Path, main, bulk)
	if err != nil {
		return err
	}
	registered, err := gitWorktree(ctx, gitDir, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return err
	}
	if !isLinkedCheckout(registered, wt.Path) {
		return fmt.Errorf("task checkout must be a registered linked worktree")
	}
	wt.GitDir, wt.PublishedCommit = gitDir, published
	if err := d.Board.SetTaskWorktree(task.TaskID, wt); err != nil {
		return err
	}
	remove := []string{"worktree", "remove"}
	if dirty {
		remove = append(remove, "--force")
	}
	if _, err := gitWorktree(ctx, gitDir, append(remove, "--", wt.Path)...); err != nil {
		return err
	}
	wt.Path = ""
	return d.Board.SetTaskWorktree(task.TaskID, wt)
}

func checkoutCommit(ctx context.Context, wt board.TaskWorktree) (string, error) {
	head, err := gitWorktree(ctx, wt.Path, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", err
	}
	if head == wt.BaseCommit {
		return "", fmt.Errorf("worktree has no task commit beyond its base")
	}
	return head, nil
}

func publishedMain(ctx context.Context, cwd, published string) (string, error) {
	// Fetch the specific remote branch to avoid trusting a stale tracking ref.
	if _, err := gitWorktree(ctx, cwd, "fetch", "--no-tags", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return "", err
	}
	main, err := gitWorktree(ctx, cwd, "rev-parse", "--verify", "refs/remotes/origin/main^{commit}")
	if err != nil {
		return "", err
	}
	if _, err := gitWorktree(ctx, cwd, "merge-base", "--is-ancestor", published, main); err != nil {
		return "", fmt.Errorf("published commit is not on origin/main: %w", err)
	}
	return main, nil
}

func isLinkedCheckout(list, checkout string) bool {
	entries := strings.Split(list, "\x00\x00")
	for _, entry := range entries[1:] {
		if strings.HasPrefix(entry, "worktree "+checkout+"\x00") {
			return true
		}
	}
	return false
}

func verifyRemovableCheckout(ctx context.Context, cwd, main string, requireClean bool) (bool, error) {
	head, err := gitWorktree(ctx, cwd, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return false, err
	}
	if _, err := gitWorktree(ctx, cwd, "merge-base", "--is-ancestor", head, main); err != nil {
		return false, fmt.Errorf("worktree HEAD is not on origin/main: %w", err)
	}
	ignored, err := gitWorktree(ctx, cwd, "ls-files", "--others", "--ignored", "--exclude-standard", "-z")
	if err != nil {
		return false, err
	}
	if ignored != "" {
		return false, fmt.Errorf("worktree contains ignored files")
	}
	if _, err := gitWorktree(ctx, cwd, "diff", "--cached", "--quiet", "HEAD", "--"); err != nil {
		return false, fmt.Errorf("worktree contains staged changes: %w", err)
	}
	if err := verifyVisibleIndex(ctx, cwd); err != nil {
		return false, err
	}
	status, err := gitWorktree(ctx, cwd, "status", "--porcelain=v1", "--untracked-files=all", "--ignore-submodules=none", "-z")
	if err != nil || status == "" {
		return false, err
	}
	if requireClean {
		return false, fmt.Errorf("worktree contains unstaged or untracked changes")
	}
	return true, verifyPublishedChanges(ctx, cwd, head, main)
}

func verifyVisibleIndex(ctx context.Context, cwd string) error {
	list, err := gitWorktree(ctx, cwd, "ls-files", "-v", "-z")
	if err != nil {
		return err
	}
	for _, entry := range strings.Split(list, "\x00") {
		if entry != "" && (entry[0] == 'S' || (entry[0] >= 'a' && entry[0] <= 'z')) {
			return fmt.Errorf("worktree contains skip-worktree or assume-unchanged index entries")
		}
	}
	return nil
}

func verifyPublishedChanges(ctx context.Context, cwd, head, main string) error {
	scratch, err := os.MkdirTemp("", "dok3-cleanup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	run := func(args ...string) (string, error) {
		return gitWithEnv(ctx, cwd, []string{"GIT_INDEX_FILE=" + filepath.Join(scratch, "index")}, args...)
	}
	if _, err := run("read-tree", head); err != nil {
		return err
	}
	if _, err := run("add", "-A", "--", "."); err != nil {
		return err
	}
	index, err := run("ls-files", "--stage", "-z")
	if err != nil {
		return err
	}
	for _, entry := range strings.Split(index, "\x00") {
		if strings.HasPrefix(entry, "160000 ") {
			return fmt.Errorf("dirty worktrees with Git submodules require manual cleanup")
		}
	}
	changed, err := run("diff", "--cached", "--no-renames", "--name-only", "-z", head, "--")
	if err != nil {
		return err
	}
	if changed == "" {
		return fmt.Errorf("worktree reports changes that cannot be represented safely")
	}
	for _, path := range strings.Split(strings.TrimSuffix(changed, "\x00"), "\x00") {
		if _, err := run("--literal-pathspecs", "diff", "--cached", "--quiet", main, "--", path); err != nil {
			return fmt.Errorf("worktree has changes not present on origin/main: %w", err)
		}
	}
	return nil
}
