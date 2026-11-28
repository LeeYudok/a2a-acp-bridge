package board

import (
	"fmt"
	"path/filepath"
)

// TaskWorktree records the checkout created for a single delegation.
type TaskWorktree struct {
	BaseCommit string `json:"base_commit"`
	Path       string `json:"path,omitempty"`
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
				task.Worktree = &workspace
				task.UpdatedAt = nowSeconds()
				return b.save(st)
			}
		}
		return fmt.Errorf("task %q not found", taskID)
	})
}
