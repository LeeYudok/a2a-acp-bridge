package cli

import (
	"context"
	"flag"
	"fmt"
	"strings"

	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

func runQueueCmd(ctx context.Context, d *dispatch.Dispatcher, cwd string, rest []string) error {
	if len(rest) == 0 {
		return runQueueStatus(ctx, d)
	}
	sub, args := rest[0], rest[1:]
	switch sub {
	case "status":
		return runQueueStatus(ctx, d)
	case "dispatch":
		return runQueueDispatch(ctx, d)
	case "enqueue":
		return runQueueEnqueue(ctx, d, cwd, args)
	case "approve":
		return runQueueApprove(ctx, d, args)
	case "agent-return":
		return runQueueAgentReturn(ctx, d, args)
	default:
		return fmt.Errorf("queue: 알 수 없는 하위 명령 %q (enqueue|approve|status|dispatch|agent-return)", sub)
	}
}

func runQueueStatus(ctx context.Context, d *dispatch.Dispatcher) error {
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_task_queue", map[string]any{"action": "status"})
	return printResult(res, err)
}

func runQueueDispatch(ctx context.Context, d *dispatch.Dispatcher) error {
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_task_queue", map[string]any{"action": "dispatch"})
	return printResult(res, err)
}

func runQueueApprove(ctx context.Context, d *dispatch.Dispatcher, rest []string) error {
	fs := flag.NewFlagSet("queue approve", flag.ContinueOnError)
	from := fs.String("from", "", "승인자 (user 또는 활성 지휘자)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("queue approve: task_id 인자가 필요합니다")
	}
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_task_queue", map[string]any{
		"action":     "approve",
		"task_id":    fs.Arg(0),
		"from_agent": *from,
	})
	return printResult(res, err)
}

func runQueueAgentReturn(ctx context.Context, d *dispatch.Dispatcher, rest []string) error {
	fs := flag.NewFlagSet("queue agent-return", flag.ContinueOnError)
	agentID := fs.String("agent", "", "복귀한 에이전트 ID (선택)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	target := *agentID
	if target == "" && fs.NArg() > 0 {
		target = fs.Arg(0)
	}
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_task_queue", map[string]any{
		"action":   "agent_return",
		"agent_id": target,
	})
	return printResult(res, err)
}

func runQueueEnqueue(ctx context.Context, d *dispatch.Dispatcher, cwd string, rest []string) error {
	fs := flag.NewFlagSet("queue enqueue", flag.ContinueOnError)
	title := fs.String("title", "", "작업 제목")
	approved := fs.Bool("approved", false, "즉시 실행 승인 여부")
	priority := fs.Int("priority", 0, "우선순위(클수록 먼저 배정)")
	depends := fs.String("depends", "", "선행 작업 ID 목록(쉼표 구분)")
	agentList := fs.String("agents", "", "허용/선호 에이전트 목록(쉼표 구분)")
	caps := fs.String("caps", "", "필요 역량 목록(쉼표 구분)")
	issueRef := fs.String("issue", "", "연관 이슈 참조 (예: #108)")
	scope := fs.String("scope", "", "사용자 작업 범위 ID")
	worktree := fs.String("worktree", "", "Git revision for a new task checkout (e.g. HEAD)")
	workDir := fs.String("cwd", cwd, "작업 디렉터리")
	sandbox := fs.String("sandbox", "", "샌드박스 모드")
	permMode := fs.String("permission-mode", "", "Claude 권한 모드")
	mode := fs.String("mode", "", "ACP 실행 모드")
	model := fs.String("model", "", "모델 ID")
	readOnly := fs.Bool("read-only", false, "읽기 전용 작업 여부")
	from := fs.String("from", "", "등록자")
	job := addJobFlags(fs)
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("queue enqueue: 프롬프트 인자가 필요합니다")
	}
	args := job.apply(fs, map[string]any{
		"action":                "enqueue",
		"title":                 *title,
		"prompt":                fs.Arg(0),
		"approved":              *approved,
		"priority":              *priority,
		"depends_on":            splitCSV(*depends),
		"agents":                splitCSV(*agentList),
		"required_capabilities": splitCSV(*caps),
		"issue_ref":             *issueRef,
		"scope":                 *scope,
		"worktree_base":         *worktree,
		"cwd":                   explicitFlag(fs, "cwd", *workDir),
		"sandbox":               *sandbox,
		"permission_mode":       *permMode,
		"mode":                  *mode,
		"model":                 *model,
		"read_only":             *readOnly,
		"from_agent":            *from,
	})
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_task_queue", args)
	return printResult(res, err)
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return out
}
