package cli

import (
	"context"
	"flag"
	"fmt"
	"strconv"
	"strings"

	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

func runAskWorkCmd(ctx context.Context, d *dispatch.Dispatcher, cwd string, rest []string) error {
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		switch rest[0] {
		case "status":
			return runAskWorkStatus(ctx, d, rest[1:])
		case "check":
			return runAskWorkCheck(ctx, d)
		case "claim":
			return runAskWorkClaim(ctx, d, cwd, rest[1:])
		case "forbid":
			return runAskWorkForbid(ctx, d, rest[1:])
		}
	}
	fs := flag.NewFlagSet("ask-work", flag.ContinueOnError)
	from := fs.String("from", "", "요청 발신 에이전트 (기본: A2A_AGENT_ID 또는 user)")
	to := fs.String("to", "", "수신 지휘자 (생략 시 활성 지휘자)")
	session := fs.String("session", "", "세션 이름 또는 ID")
	caps := fs.String("capabilities", "", "할 수 있는 일 목록(쉼표 구분, 예: 구현,리뷰,조사)")
	quota := fs.String("quota", "", "남은 사용량(예: 80%)")
	pending := fs.String("pending", "", "원래 작업의 미완 항목(쉼표 구분)")
	activeTasks := fs.Int("active-tasks", -1, "현재 들고 있는 작업 수 (-1이면 자동 집계)")
	respTimeout := fs.String("response-timeout", "", "지휘자 응답 제한 시간(예: 3m)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	args := map[string]any{
		"action":           "request",
		"from_agent":       *from,
		"to_agent":         *to,
		"session":          *session,
		"capabilities":     *caps,
		"remaining_quota":  *quota,
		"pending_items":    *pending,
		"response_timeout": *respTimeout,
	}
	if *activeTasks >= 0 {
		args["active_tasks"] = *activeTasks
	}
	if fs.NArg() > 0 {
		args["note"] = fs.Arg(0)
	}
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_request_work", args)
	return printResult(res, err)
}

func runAskWorkStatus(ctx context.Context, d *dispatch.Dispatcher, rest []string) error {
	fs := flag.NewFlagSet("ask-work status", flag.ContinueOnError)
	statusFilter := fs.String("status", "", "필터 (pending|answered|unanswered|self_claimed)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_request_work", map[string]any{
		"action": "status", "status_filter": *statusFilter,
	})
	return printResult(res, err)
}

func runAskWorkCheck(ctx context.Context, d *dispatch.Dispatcher) error {
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_request_work", map[string]any{"action": "check_timeouts"})
	return printResult(res, err)
}

func runAskWorkClaim(ctx context.Context, d *dispatch.Dispatcher, cwd string, rest []string) error {
	fs := flag.NewFlagSet("ask-work claim", flag.ContinueOnError)
	from := fs.String("from", "", "요청 에이전트")
	reqID := fs.String("request-id", "", "대상 일 요청 ID (생략 시 최근 unanswered)")
	workDir := fs.String("cwd", cwd, "저장소 디렉터리")
	branch := fs.String("branch", "", "작업 브랜치(선택)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_request_work", map[string]any{
		"action":     "claim",
		"from_agent": *from,
		"request_id": *reqID,
		"cwd":        resolveWorkDir(*workDir, cwd),
		"branch":     *branch,
	})
	return printResult(res, err)
}

func runAskWorkForbid(ctx context.Context, d *dispatch.Dispatcher, rest []string) error {
	fs := flag.NewFlagSet("ask-work forbid", flag.ContinueOnError)
	from := fs.String("from", "", "지휘자 에이전트 ID")
	issuesRaw := fs.String("issues", "", "금지 이슈 번호 목록(쉼표 구분, 예: 99,105)")
	scopes := fs.String("scopes", "", "금지 범위·파일 키워드(쉼표 구분)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	issues, err := parseIssueNumbers(*issuesRaw)
	if err != nil {
		return fmt.Errorf("ask-work forbid: %w", err)
	}
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_request_work", map[string]any{
		"action":           "forbid",
		"from_agent":       *from,
		"forbidden_issues": issues,
		"forbidden_scopes": *scopes,
	})
	return printResult(res, err)
}

func runRollcallCmd(ctx context.Context, d *dispatch.Dispatcher, rest []string) error {
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		switch rest[0] {
		case "status":
			return runRollcallStatus(ctx, d, rest[1:])
		case "respond":
			return runRollcallRespond(ctx, d, rest[1:])
		case "check":
			return runRollcallCheck(ctx, d)
		case "progress-check":
			return runRollcallProgressCheck(ctx, d, rest[1:])
		}
	}
	fs := flag.NewFlagSet("rollcall", flag.ContinueOnError)
	from := fs.String("from", "", "점호 발신 지휘자")
	targets := fs.String("targets", "", "점호 대상 에이전트(쉼표 구분, 생략 시 전체)")
	timeout := fs.String("timeout", "", "무응답 판정 시간(예: 3m)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_rollcall", map[string]any{
		"action":     "start",
		"from_agent": *from,
		"targets":    *targets,
		"timeout":    *timeout,
	})
	return printResult(res, err)
}

func runRollcallStatus(ctx context.Context, d *dispatch.Dispatcher, rest []string) error {
	fs := flag.NewFlagSet("rollcall status", flag.ContinueOnError)
	id := fs.String("id", "", "점호 ID (생략 시 가장 최근)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_rollcall", map[string]any{"action": "status", "rollcall_id": *id})
	return printResult(res, err)
}

func runRollcallRespond(ctx context.Context, d *dispatch.Dispatcher, rest []string) error {
	fs := flag.NewFlagSet("rollcall respond", flag.ContinueOnError)
	id := fs.String("id", "", "점호 ID (생략 시 가장 최근)")
	from := fs.String("from", "", "응답 에이전트")
	session := fs.String("session", "", "세션 이름")
	state := fs.String("state", "", "현재 상태 (working|idle|blocked)")
	work := fs.String("work", "", "지금 하는 일 또는 결과 지점")
	blocker := fs.String("blocker", "", "막힌 이유")
	quota := fs.String("quota", "", "남은 사용량")
	pending := fs.String("pending", "", "원래 작업 미완 항목(쉼표 구분)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	args := map[string]any{
		"action":          "respond",
		"rollcall_id":     *id,
		"from_agent":      *from,
		"session":         *session,
		"reported_state":  *state,
		"current_work":    *work,
		"blocker":         *blocker,
		"remaining_quota": *quota,
		"pending_items":   *pending,
	}
	if fs.NArg() > 0 {
		args["content"] = fs.Arg(0)
	}
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_rollcall", args)
	return printResult(res, err)
}

func runRollcallCheck(ctx context.Context, d *dispatch.Dispatcher) error {
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_rollcall", map[string]any{"action": "check"})
	return printResult(res, err)
}

func runRollcallProgressCheck(ctx context.Context, d *dispatch.Dispatcher, rest []string) error {
	fs := flag.NewFlagSet("rollcall progress-check", flag.ContinueOnError)
	after := fs.String("after", "", "무갱신 기준 시간 (예: 10m)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_rollcall", map[string]any{
		"action": "progress_check", "progress_check_after": *after,
	})
	return printResult(res, err)
}

func parseIssueNumbers(raw string) ([]int, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var out []int
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(part), "#"))
		if part == "" {
			continue
		}
		n, err := strconv.Atoi(part)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("잘못된 이슈 번호: %q", part)
		}
		out = append(out, n)
	}
	return out, nil
}
