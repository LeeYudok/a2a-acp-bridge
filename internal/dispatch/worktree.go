package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

func (d *Dispatcher) startDelegation(ctx context.Context, args map[string]any, cwd *string, from, to, prompt, session string) (board.Message, error) {
	base := strArg(args, "worktree_base", "")
	families := agents.Families(agents.Cards())
	if base == "" {
		group, _ := ctx.Value(groupContextKey{}).(groupMember)
		return d.Board.StartGroupedDelegation(from, to, prompt, session, families, group.id, group.index)
	}
	if session != "" {
		return board.Message{}, fmt.Errorf("worktree_base requires a new session; resume without worktree_base to reuse its checkout")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	source := *cwd
	commit, err := gitWorktree(ctx, source, "rev-parse", "--verify", "--end-of-options", base+"^{commit}")
	if err != nil {
		return board.Message{}, err
	}
	root, err := d.Board.WorktreeRoot()
	if err != nil {
		return board.Message{}, err
	}
	group, _ := ctx.Value(groupContextKey{}).(groupMember)
	msg, err := d.Board.StartGroupedDelegation(from, to, prompt, session, families, group.id, group.index)
	if err != nil {
		return board.Message{}, err
	}
	stopHeartbeat := d.keepDelegationAlive(ctx, msg.TaskID)
	defer stopHeartbeat()
	workspace, err := d.createTaskWorktree(ctx, source, root, msg.TaskID, commit)
	if err != nil {
		_, boardErr := d.Board.UpsertTask(from, to, prompt, "failed", msg.TaskID, session)
		return board.Message{}, errors.Join(fmt.Errorf("prepare task %s: %w", msg.TaskID, err), boardErr)
	}
	*cwd = workspace.Path
	return msg, nil
}

func (d *Dispatcher) createTaskWorktree(ctx context.Context, source, root, taskID, commit string) (board.TaskWorktree, error) {
	if err := os.MkdirAll(root, 0700); err != nil {
		return board.TaskWorktree{}, fmt.Errorf("create worktree root: %w", err)
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return board.TaskWorktree{}, fmt.Errorf("resolve worktree root: %w", err)
	}
	path, err := os.MkdirTemp(root, taskID+"-")
	if err != nil {
		return board.TaskWorktree{}, fmt.Errorf("reserve task checkout: %w", err)
	}
	if _, err := gitWorktree(ctx, source, "worktree", "add", "--detach", "--", path, commit); err != nil {
		return board.TaskWorktree{}, errors.Join(err, discardUnpublishedWorktree(ctx, source, path))
	}
	workspace := board.TaskWorktree{BaseCommit: commit, Path: path}
	if err := d.Board.SetTaskWorktree(taskID, workspace); err != nil {
		return board.TaskWorktree{}, errors.Join(err, discardUnpublishedWorktree(ctx, source, path))
	}
	return workspace, nil
}

func discardUnpublishedWorktree(ctx context.Context, source, path string) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	list, err := gitWorktree(cleanupCtx, source, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return err
	}
	for _, field := range strings.Split(list, "\x00") {
		if field == "worktree "+path {
			_, err := gitWorktree(cleanupCtx, source, "worktree", "remove", "--force", "--", path)
			return err
		}
	}
	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("remove unpublished checkout: %w", err)
	}
	return nil
}

func gitWorktree(ctx context.Context, cwd string, args ...string) (string, error) {
	return gitWithEnv(ctx, cwd, nil, args...)
}

func gitWithEnv(ctx context.Context, cwd string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=" + os.DevNull}, args...)...)
	cmd.Dir = cwd
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GIT_") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0")
	cmd.Env = append(cmd.Env, env...)
	cmd.WaitDelay = 2 * time.Second
	var stderr strings.Builder
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(output)), nil
}

func (d *Dispatcher) guardCheckout(cwd, from, to, prompt, taskID, session string) (func(), error) {
	release, err := d.Board.TryLockWorktree(cwd)
	if err != nil {
		_, stateErr := d.Board.UpsertTask(from, to, prompt, "failed", taskID, session)
		return nil, errors.Join(fmt.Errorf("acquire task checkout: %w", err), stateErr)
	}
	return release, nil
}
