package dispatch

import (
	"context"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// MergedCleanupResult records why a finished checkout was removed or left in place.
type MergedCleanupResult struct {
	TaskID  string `json:"task_id"`
	Cleaned bool   `json:"cleaned"`
	Reason  string `json:"reason,omitempty"`
}

// CleanupMergedWorktrees removes clean, finished task checkouts published on origin/main.
func (d *Dispatcher) CleanupMergedWorktrees(ctx context.Context) ([]MergedCleanupResult, error) {
	tasks, err := d.Board.ListTasks(0)
	if err != nil {
		return nil, err
	}
	results := []MergedCleanupResult{}
	for _, task := range tasks {
		if err := ctx.Err(); err != nil {
			return results, err
		}
		if finishedCheckout(task) && task.Worktree.Path != "" {
			results = append(results, d.cleanupMergedCheckout(ctx, task))
		}
	}
	return results, nil
}

func (d *Dispatcher) cleanupMergedCheckout(ctx context.Context, task board.Task) MergedCleanupResult {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	result := MergedCleanupResult{TaskID: task.TaskID}
	if err := d.cleanupWorktree(ctx, task, ""); err != nil {
		result.Reason = err.Error()
	} else {
		result.Cleaned = true
	}
	return result
}
