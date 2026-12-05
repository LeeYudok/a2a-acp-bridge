package cli

import (
	"context"
	"flag"
	"fmt"

	"github.com/LeeYudok/dok3orchestrator/internal/acp"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

func runAskAgyCmd(ctx context.Context, d *dispatch.Dispatcher, cwd string, rest []string) error {
	fs := flag.NewFlagSet("ask-agy", flag.ContinueOnError)
	worktree := fs.String("worktree", "", "Git revision for a new task checkout (e.g. HEAD)")
	sid := fs.String("session-id", "", "이어갈 ACP 세션 ID")
	sname := fs.String("s", "", "acpx 스타일의 명명 세션 (예: backend, docs)")
	mode := fs.String("mode", "", "실행 모드 (auto|accept-edits|plan)")
	model := fs.String("model", "", "모델 ID")
	noWait := fs.Bool("no-wait", false, "비동기 큐 등록 후 즉시 반환")
	workDir := fs.String("cwd", cwd, "작업 디렉터리")
	timeout := fs.Duration("timeout", defaultCommandTimeout, "실행 타임아웃 (예: 3m, 10m)")
	from := fs.String("from", "", "보드에 기록할 발신자 (agy|codex|claude|user, 기본: A2A_AGENT_ID 또는 user)")
	job := addJobFlags(fs)
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("ask-agy: 프롬프트 인자가 필요합니다")
	}
	cmdCtx, cancel, err := withCommandTimeout(ctx, *timeout)
	if err != nil {
		return fmt.Errorf("ask-agy: %w", err)
	}
	defer cancel()
	d.AsyncTimeout = *timeout
	res, err := d.CallTool(cmdCtx, "acp_delegate_to_agy", job.apply(fs, map[string]any{
		"worktree_base": *worktree,
		"prompt":        fs.Arg(0),
		"session_id":    *sid,
		"session_name":  *sname,
		"mode":          *mode,
		"model":         *model,
		"async":         *noWait,
		"cwd":           explicitFlag(fs, "cwd", *workDir),
		"from_agent":    *from,
	}))
	return printResult(res, err)
}

func runAgySessionsCmd(ctx context.Context, pool *acp.SessionPool, cwd string, args []string) error {
	fs := flag.NewFlagSet("agy-sessions", flag.ContinueOnError)
	cursor := fs.String("cursor", "", "AGY가 반환한 다음 목록 커서")
	workDir := fs.String("cwd", cwd, "세션을 조회할 작업 디렉터리")
	timeout := fs.Duration("timeout", defaultCommandTimeout, "실행 타임아웃 (예: 3m, 10m)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("agy-sessions는 위치 인자를 받지 않습니다")
	}
	cmdCtx, cancel, err := withCommandTimeout(ctx, *timeout)
	if err != nil {
		return fmt.Errorf("agy-sessions: %w", err)
	}
	defer cancel()
	page, err := pool.ListSessions(cmdCtx, resolveWorkDir(*workDir, cwd), *cursor)
	return printResult(page, err)
}

func runAskCodexCmd(ctx context.Context, d *dispatch.Dispatcher, cwd string, rest []string) error {
	fs := flag.NewFlagSet("ask-codex", flag.ContinueOnError)
	worktree := fs.String("worktree", "", "Git revision for a new task checkout (e.g. HEAD)")
	agent := fs.String("agent", "", "등록된 Codex 에이전트 ID")
	tid := fs.String("thread-id", "", "이어갈 Codex 스레드 ID")
	sname := fs.String("s", "", "acpx 스타일의 명명 세션")
	sandbox := fs.String("sandbox", "", "샌드박스 모드 (새 실행 기본: workspace-write)")
	noWait := fs.Bool("no-wait", false, "비동기 큐 등록 후 즉시 반환")
	workDir := fs.String("cwd", cwd, "작업 디렉터리")
	timeout := fs.Duration("timeout", defaultCommandTimeout, "실행 타임아웃 (예: 3m, 10m)")
	from := fs.String("from", "", "보드에 기록할 발신자 (agy|codex|claude|user, 기본: A2A_AGENT_ID 또는 user)")
	job := addJobFlags(fs)
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("ask-codex: 프롬프트 인자가 필요합니다")
	}
	cmdCtx, cancel, err := withCommandTimeout(ctx, *timeout)
	if err != nil {
		return fmt.Errorf("ask-codex: %w", err)
	}
	defer cancel()
	d.AsyncTimeout = *timeout
	res, err := d.CallTool(cmdCtx, "a2a_delegate_to_codex", job.apply(fs, map[string]any{
		"worktree_base": *worktree,
		"agent":         *agent,
		"prompt":        fs.Arg(0),
		"thread_id":     *tid,
		"session_name":  *sname,
		"sandbox":       *sandbox,
		"async":         *noWait,
		"cwd":           explicitFlag(fs, "cwd", *workDir),
		"from_agent":    *from,
	}))
	return printResult(res, err)
}

var sessionActions = map[string]string{
	"sessions":  "status",
	"status":    "status",
	"cancel":    "cancel",
	"set-mode":  "set_mode",
	"set-model": "set_model",
	"close":     "close",
}

func runSessionCtrlCmd(ctx context.Context, d *dispatch.Dispatcher, cwd, sub string, rest []string) error {
	if sub == "status" && hasTaskStatusFlags(rest) {
		return runTaskStatusCmd(ctx, d, rest)
	}
	fs := flag.NewFlagSet(sub, flag.ContinueOnError)
	session := fs.String("s", "", "대상 세션 이름 또는 session_id")
	mode := fs.String("mode", "auto", "모드 (auto|accept-edits|plan)")
	model := fs.String("model", "", "모델 ID")
	workDir := fs.String("cwd", cwd, "작업 디렉터리")
	timeout := fs.Duration("timeout", defaultCommandTimeout, "실행 타임아웃 (예: 3m, 10m)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	cmdCtx, cancel, err := withCommandTimeout(ctx, *timeout)
	if err != nil {
		return fmt.Errorf("%s: %w", sub, err)
	}
	defer cancel()
	target := *session
	if target == "" && fs.NArg() > 0 {
		target = fs.Arg(0)
	}
	res, err := d.CallTool(cmdCtx, "acp_session_control", map[string]any{
		"action":  sessionActions[sub],
		"session": target,
		"mode":    *mode,
		"model":   *model,
		"cwd":     resolveWorkDir(*workDir, cwd),
	})
	return printResult(res, err)
}

func runSendCmd(ctx context.Context, d *dispatch.Dispatcher, rest []string) error {
	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	from := fs.String("from", "", "발신 에이전트 (agy|codex|claude|user, 기본: A2A_AGENT_ID 또는 user)")
	to := fs.String("to", "codex", "수신 에이전트 (agy|codex|claude)")
	intent := fs.String("intent", "", "메시지 의도 (delegate|review|reply|chat|sync|request_work|rollcall|progress_check)")
	taskID := fs.String("task-id", "", "태스크 ID")
	replyTo := fs.String("reply-to", "", "답하는 메시지 ID. 주면 그 메시지의 task_id 를 이어 쓴다(#95)")
	toSession := fs.String("to-session", "", "대상 대화형 세션 ID(a2a_register_session). 주면 그 창 하나로만 라우팅된다(#91)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("send: 메시지 본문이 필요합니다")
	}
	toAgent := *to
	if *replyTo != "" || *toSession != "" {
		toAgent = explicitFlag(fs, "to", *to) // -to 를 안 줬으면 원 발신자 또는 대상 세션의 에이전트로 보낸다
	}
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_send_message", map[string]any{
		"from_agent": *from,
		"to_agent":   toAgent,
		"intent":     *intent,
		"task_id":    *taskID,
		"reply_to":   *replyTo,
		"to_session": *toSession,
		"content":    fs.Arg(0),
	})
	return printResult(res, err)
}

func runInboxCmd(ctx context.Context, d *dispatch.Dispatcher, rest []string) error {
	fs := flag.NewFlagSet("inbox", flag.ContinueOnError)
	all := fs.Bool("all", false, "읽은 메시지 포함 조회")
	peek := fs.Bool("peek", false, "읽음 표시 없이 조회(mark_read=false)")
	oldest := fs.Bool("oldest", false, "20건을 넘으면 가장 최근 대신 가장 오래된 것부터 조회(order=oldest)")
	session := fs.String("session", "", "수신할 대화형 세션 ID(자기 세션 앞 + 종류 전체 앞 메시지 조회, #89)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	order := "newest"
	if *oldest {
		order = "oldest"
	}
	agentID := ""
	if fs.NArg() > 0 {
		agentID = fs.Arg(0)
	}
	if agentID == "" && *session == "" {
		return fmt.Errorf("inbox: 에이전트 ID(agy|codex|claude|user 등) 또는 -session 이 필요합니다")
	}
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_receive_messages", map[string]any{
		"agent_id":    agentID,
		"session_id":  *session,
		"unread_only": !*all,
		"mark_read":   !*peek,
		"order":       order,
	})
	return printResult(res, err)
}

func runAskClaudeCmd(ctx context.Context, d *dispatch.Dispatcher, cwd string, rest []string) error {
	fs := flag.NewFlagSet("ask-claude", flag.ContinueOnError)
	worktree := fs.String("worktree", "", "Git revision for a new task checkout (e.g. HEAD)")
	sid := fs.String("session-id", "", "이어갈 Claude Code 세션 ID")
	sname := fs.String("s", "", "acpx 스타일의 명명 세션")
	mode := fs.String("permission-mode", "plan", "권한 모드 (plan|default|acceptEdits)")
	noWait := fs.Bool("no-wait", false, "비동기 큐 등록 후 즉시 반환")
	workDir := fs.String("cwd", cwd, "작업 디렉터리")
	timeout := fs.Duration("timeout", defaultCommandTimeout, "실행 타임아웃 (예: 3m, 10m)")
	from := fs.String("from", "", "보드에 기록할 발신자 (agy|codex|claude|user, 기본: A2A_AGENT_ID 또는 user)")
	job := addJobFlags(fs)
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("ask-claude: 프롬프트 인자가 필요합니다")
	}
	cmdCtx, cancel, err := withCommandTimeout(ctx, *timeout)
	if err != nil {
		return fmt.Errorf("ask-claude: %w", err)
	}
	defer cancel()
	d.AsyncTimeout = *timeout
	res, err := d.CallTool(cmdCtx, "a2a_delegate_to_claude", job.apply(fs, map[string]any{
		"worktree_base":   *worktree,
		"prompt":          fs.Arg(0),
		"session_id":      *sid,
		"session_name":    *sname,
		"permission_mode": *mode,
		"async":           *noWait,
		"cwd":             explicitFlag(fs, "cwd", *workDir),
		"from_agent":      *from,
	}))
	return printResult(res, err)
}

func runAskAgentCmd(ctx context.Context, d *dispatch.Dispatcher, cwd string, rest []string) error {
	fs := flag.NewFlagSet("ask-agent", flag.ContinueOnError)
	worktree := fs.String("worktree", "", "Git revision for a new task checkout (e.g. HEAD)")
	agentID := fs.String("agent", "", "대상 에이전트 ID (예: pi, hermes, codex, claude, agy)")
	sid := fs.String("session-id", "", "이어갈 세션 ID")
	sname := fs.String("s", "", "acpx 스타일의 명명 세션")
	sandbox := fs.String("sandbox", "", "샌드박스 모드 (read-only|workspace-write)")
	permMode := fs.String("permission-mode", "", "Claude 권한 모드 (plan|default|acceptEdits)")
	mode := fs.String("mode", "", "ACP 실행 모드 (auto|accept-edits|plan)")
	model := fs.String("model", "", "모델 ID")
	noWait := fs.Bool("no-wait", false, "비동기 큐 등록 후 즉시 반환")
	workDir := fs.String("cwd", cwd, "작업 디렉터리")
	timeout := fs.Duration("timeout", defaultCommandTimeout, "실행 타임아웃 (예: 3m, 10m)")
	from := fs.String("from", "", "보드에 기록할 발신자")
	job := addJobFlags(fs)
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if *agentID == "" || fs.NArg() < 1 {
		return fmt.Errorf("ask-agent: --agent 와 프롬프트 인자가 필요합니다")
	}
	cmdCtx, cancel, err := withCommandTimeout(ctx, *timeout)
	if err != nil {
		return fmt.Errorf("ask-agent: %w", err)
	}
	defer cancel()
	d.AsyncTimeout = *timeout
	res, err := d.CallTool(cmdCtx, "a2a_delegate_to_agent", job.apply(fs, map[string]any{
		"worktree_base":   *worktree,
		"agent_id":        *agentID,
		"prompt":          fs.Arg(0),
		"session_id":      *sid,
		"session_name":    *sname,
		"sandbox":         *sandbox,
		"permission_mode": *permMode,
		"mode":            *mode,
		"model":           *model,
		"async":           *noWait,
		"cwd":             explicitFlag(fs, "cwd", *workDir),
		"from_agent":      *from,
	}))
	return printResult(res, err)
}
