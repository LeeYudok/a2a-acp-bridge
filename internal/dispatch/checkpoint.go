package dispatch

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

type CheckpointResult struct {
	TaskID string `json:"task_id"`
	Commit string `json:"checkpoint_commit"`
}

func (d *Dispatcher) callCheckpoint(ctx context.Context, args map[string]any) (CheckpointResult, error) {
	task, err := d.checkpointSource(strArg(args, "task_id", ""))
	if err != nil {
		return CheckpointResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if task.Worktree.Path == "" {
		return CheckpointResult{}, fmt.Errorf("task checkout was already cleaned")
	}
	release, err := d.Board.TryLockWorktree(task.Worktree.Path)
	if err != nil {
		return CheckpointResult{}, fmt.Errorf("checkout is busy: %w", err)
	}
	defer release()
	commit, err := checkpointFiles(ctx, task.Worktree.Path, task.TaskID)
	return CheckpointResult{TaskID: task.TaskID, Commit: commit}, err
}

func (d *Dispatcher) checkpointSource(id string) (board.Task, error) {
	task, err := d.Board.GetTask(id)
	if err != nil {
		return board.Task{}, err
	}
	if task.Worktree == nil || (task.Worktree.Path == "" && task.Worktree.GitDir == "") {
		return board.Task{}, fmt.Errorf("task %q has no managed worktree", id)
	}
	if task.State != "completed" && task.State != "failed" && task.State != "canceled" {
		return board.Task{}, fmt.Errorf("task %q must be completed or failed to use checkpoints", id)
	}
	return task, nil
}

func checkpointFiles(ctx context.Context, source, taskID string) (string, error) {
	scratch, err := os.MkdirTemp("", "dok3-checkpoint-")
	if err != nil {
		return "", fmt.Errorf("reserve temporary checkpoint index: %w", err)
	}
	defer os.RemoveAll(scratch)
	run := func(args ...string) (string, error) {
		return gitWithEnv(ctx, source, []string{"GIT_INDEX_FILE=" + filepath.Join(scratch, "index")}, args...)
	}
	parent, err := run("rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", err
	}
	sourceGit := func(args ...string) (string, error) { return gitWorktree(ctx, source, args...) }
	if err := prepareCheckpointIndex(sourceGit, run, filepath.Join(scratch, "index"), parent); err != nil {
		return "", err
	}
	if _, err := run("add", "-A", "--", "."); err != nil {
		return "", err
	}
	tree, err := run("write-tree")
	if err != nil {
		return "", err
	}
	commit, err := run("-c", "user.name=dok3orchestrator", "-c", "user.email=dok3orchestrator@localhost",
		"-c", "commit.gpgSign=false", "commit-tree", tree, "-p", parent, "-m", "Task checkpoint "+taskID)
	if err != nil {
		return "", err
	}
	if _, err := run("update-ref", checkpointRef(taskID, commit), commit); err != nil {
		return "", err
	}
	return commit, nil
}

func checkpointRef(taskID, commit string) string {
	return "refs/dok3/checkpoints/" + taskID + "/" + commit
}

func (d *Dispatcher) callRestoreCheckpoint(ctx context.Context, args map[string]any) (board.Task, error) {
	commit := strArg(args, "commit", "")
	if _, err := hex.DecodeString(commit); (len(commit) != 40 && len(commit) != 64) || err != nil {
		return board.Task{}, fmt.Errorf("checkpoint commit must be a full object ID")
	}
	source, repo, err := d.restoreCheckpointSource(strArg(args, "task_id", ""), commit)
	if err != nil {
		return board.Task{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	resolved, err := gitWorktree(ctx, repo, "rev-parse", "--verify", "--end-of-options", checkpointRef(source.TaskID, commit)+"^{commit}")
	if err != nil {
		return board.Task{}, err
	}
	if resolved != commit {
		return board.Task{}, fmt.Errorf("checkpoint ref resolves to a different object")
	}
	root, err := d.Board.WorktreeRoot()
	if err != nil {
		return board.Task{}, err
	}
	task, err := d.Board.UpsertTask(d.caller(args), source.Assignee, "Restore checkpoint "+source.TaskID, "submitted", "", "")
	if err != nil {
		return board.Task{}, err
	}
	_, err = d.createTaskWorktree(ctx, repo, root, task.TaskID, commit)
	if err != nil {
		_, stateErr := d.Board.UpsertTask(task.Creator, task.Assignee, task.Title, "failed", task.TaskID, "")
		return board.Task{}, errors.Join(err, stateErr)
	}
	return d.Board.UpsertTask(task.Creator, task.Assignee, task.Title, "completed", task.TaskID, "")
}

func (d *Dispatcher) restoreCheckpointSource(id, commit string) (board.Task, string, error) {
	task, err := d.Board.GetTask(id)
	if err != nil {
		return board.Task{}, "", err
	}
	if task.Job != nil && hasHandoffCheckpoint(task.Job, commit) {
		repo := task.Job.Cwd
		if task.Worktree != nil && task.Worktree.Path != "" {
			repo = task.Worktree.Path
		} else if task.Worktree != nil && task.Worktree.GitDir != "" {
			repo = task.Worktree.GitDir
		}
		if repo != "" {
			return task, repo, nil
		}
	}
	source, err := d.checkpointSource(id)
	if err != nil {
		return board.Task{}, "", err
	}
	repo := source.Worktree.Path
	if repo == "" {
		repo = source.Worktree.GitDir
	}
	return source, repo, nil
}

func hasHandoffCheckpoint(job *board.TaskJob, commit string) bool {
	if job.Handoff != nil && job.Handoff.CheckpointCommit == commit {
		return true
	}
	for _, h := range job.HandoffHistory {
		if h.CheckpointCommit == commit {
			return true
		}
	}
	return false
}

func prepareCheckpointIndex(sourceGit, run func(...string) (string, error), temporaryIndex, parent string) error {
	index, err := sourceGit("rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return err
	}
	data, err := os.ReadFile(index)
	if errors.Is(err, os.ErrNotExist) {
		_, err = run("read-tree", parent)
		return err
	}
	if err != nil {
		return fmt.Errorf("read source index: %w", err)
	}
	if err := os.WriteFile(temporaryIndex, data, 0600); err != nil {
		return fmt.Errorf("copy source index: %w", err)
	}
	return nil
}
