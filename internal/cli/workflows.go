package cli

import (
	"context"
	"flag"
	"fmt"

	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

func runGroupCmd(ctx context.Context, d *dispatch.Dispatcher, cwd string, rest []string) error {
	fs := flag.NewFlagSet("ask-group", flag.ContinueOnError)
	agents := fs.String("agents", "", "Comma-separated worker IDs")
	base := fs.String("worktree", "HEAD", "Git revision for all worktrees")
	source := fs.String("cwd", cwd, "Source repository")
	sandbox := fs.String("sandbox", "", "Sandbox mode for Codex or Pi")
	permissionMode := fs.String("permission-mode", "", "Claude permission mode")
	mode := fs.String("mode", "", "ACP execution mode")
	quorum := fs.Int("quorum", 0, "Number of workers that must succeed (0 uses jobs.json review_quorum, default 2)")
	noWait := fs.Bool("no-wait", false, "Queue group member jobs asynchronously")
	mission := fs.Bool("mission", false, "Enable surviving group members to take over failed/rate-limited tasks (#100)")
	from := fs.String("from", "", "Sender agent recorded on the board")
	timeout := fs.Duration("timeout", defaultCommandTimeout, "Group execution timeout")
	job := addJobFlags(fs)
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: ask-group -agents codex,claude [flags] <prompt>")
	}
	ctx, cancel, err := withCommandTimeout(ctx, *timeout)
	if err != nil {
		return err
	}
	defer cancel()
	d.AsyncTimeout = *timeout
	args := job.apply(fs, map[string]any{
		"agents": *agents, "worktree_base": *base, "cwd": *source, "prompt": fs.Arg(0),
		"sandbox": *sandbox, "permission_mode": *permissionMode, "mode": *mode,
		"async": *noWait, "mission": *mission, "from_agent": *from,
	})
	if *quorum > 0 {
		args["quorum"] = *quorum
	}
	result, err := d.CallTool(ctx, "a2a_delegate_group", args)
	return printResult(result, err)
}

func runWorkflowCmd(ctx context.Context, d *dispatch.Dispatcher, sub string, rest []string) error {
	var tool string
	args := map[string]any{}
	switch {
	case sub == "group" && len(rest) == 1:
		tool, args["group_id"] = "a2a_group_status", rest[0]
	case sub == "checkpoint" && len(rest) == 1:
		tool, args["task_id"] = "a2a_task_checkpoint", rest[0]
	case sub == "cleanup-worktree" && len(rest) == 1 && rest[0] == "--merged":
		return printResult(d.CleanupMergedWorktrees(ctx))
	case sub == "cleanup-worktree" && len(rest) == 2:
		tool, args["task_id"], args["published_commit"] = "a2a_cleanup_worktree", rest[0], rest[1]
	case sub == "restore" && len(rest) == 2:
		tool, args["task_id"], args["commit"] = "a2a_restore_checkpoint", rest[0], rest[1]
	default:
		return fmt.Errorf("usage: group <group-id> | checkpoint <task-id> | restore <task-id> <commit> | cleanup-worktree <task-id> <published-commit> | cleanup-worktree --merged")
	}
	result, err := d.CallTool(ctx, tool, args)
	return printResult(result, err)
}
