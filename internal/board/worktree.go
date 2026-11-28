package board

import (
	"fmt"
	"path/filepath"
	"strings"
)

// TaskWorktree records the checkout created for a single delegation.
type TaskWorktree struct {
	BaseCommit      string `json:"base_commit"`
	GitDir          string `json:"git_dir,omitempty"`
	PublishedCommit string `json:"published_commit,omitempty"`
	Path            string `json:"path,omitempty"`
}

// WorktreeRoot returns the directory for Git checkouts alongside board state.
func (b *Board) WorktreeRoot() (string, error) {
	return filepath.Abs(filepath.Join(filepath.Dir(b.path), "worktrees"))
}

// SetTaskWorktree stores a checkout before the worker starts.
func (b *Board) SetTaskWorktree(taskID string, workspace TaskWorktree) error {
	return b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		for i := range st.Tasks {
			task := &st.Tasks[i]
			if task.TaskID == taskID {
				if previous := task.Worktree; workspace.Path == "" && previous != nil {
					closeWorktreeSessions(st.Sessions, previous.Path)
				}
				task.Worktree = &workspace
				task.UpdatedAt = nowSeconds()
				return b.save(st)
			}
		}
		return fmt.Errorf("task %q not found", taskID)
	})
}

// TryLockWorktree excludes concurrent workers and checkpoints within a managed checkout.
func (b *Board) TryLockWorktree(cwd string) (func(), error) {
	noop := func() {}
	root, err := b.WorktreeRoot()
	if err != nil {
		return noop, nil
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return noop, nil
	}
	path, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return noop, nil
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return noop, nil
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return noop, nil
	}
	name, _, _ := strings.Cut(rel, string(filepath.Separator))
	if !strings.HasPrefix(name, "task-") {
		return noop, nil
	}
	return tryLockFile(filepath.Join(root, ".locks", name))
}

func closeWorktreeSessions(sessions []NamedSession, root string) {
	if root == "" {
		return
	}
	for i := range sessions {
		session := &sessions[i]
		rel, err := filepath.Rel(root, session.Cwd)
		if !session.Closed && err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			session.Closed = true
			session.UpdatedAt = nowSeconds()
		}
	}
}
