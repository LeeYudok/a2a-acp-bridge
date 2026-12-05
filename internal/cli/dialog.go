package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

// runWaitCmd 는 a2a_wait_message 로 메시지가 올 때까지 기다린다(#91).
// 대화형 창이 이 명령을 백그라운드 태스크로 띄워 두면 메시지 도착 시 사용자 입력 없이 깨어난다.
func runWaitCmd(ctx context.Context, d *dispatch.Dispatcher, rest []string) error {
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	session := fs.String("session", "", "대기할 대화형 세션 ID (dialog register 가 준 값)")
	agent := fs.String("agent", "", "수신 에이전트 ID (기본: A2A_AGENT_ID)")
	timeout := fs.Duration("timeout", board.DefaultWaitTimeout, "최대 대기 시간 (예: 30s, 5m, 최대 10m)")
	all := fs.Bool("all", false, "읽은 메시지도 포함해 기다림")
	peek := fs.Bool("peek", false, "읽음 표시 없이 조회(mark_read=false)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("wait: 위치 인자를 받지 않습니다")
	}
	agentID := *agent
	if agentID == "" {
		agentID = os.Getenv("A2A_AGENT_ID")
	}
	if *session == "" && agentID == "" {
		return fmt.Errorf("wait: -session 또는 -agent(또는 A2A_AGENT_ID)가 필요합니다")
	}
	if *timeout < 0 || *timeout > board.MaxWaitTimeout {
		return fmt.Errorf("wait: -timeout 은 0~%s 사이여야 합니다: %s", board.MaxWaitTimeout, *timeout)
	}
	// 기다리는 시간만큼 명령 컨텍스트를 늘린다. Ctrl+C·SIGTERM 은 컨텍스트 취소로 반영된다.
	cmdCtx, cancel, err := withCommandTimeout(ctx, *timeout+30*time.Second)
	if err != nil {
		return fmt.Errorf("wait: %w", err)
	}
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_wait_message", map[string]any{
		"session_id":  *session,
		"agent_id":    agentID,
		"timeout_ms":  int64(*timeout / time.Millisecond),
		"unread_only": !*all,
		"mark_read":   !*peek,
	})
	return printResult(res, err)
}

// runDialogCmd 는 대화형 세션 레지스트리(register|heartbeat|list|close)를 다룬다(#89·#91).
// `dok3orchestrator session ...` 과 `dok3orchestrator dialog ...` 모두 이 경로를 탄다.
func runDialogCmd(ctx context.Context, d *dispatch.Dispatcher, cwd string, rest []string) error {
	action := "list"
	if len(rest) > 0 && rest[0] != "" && rest[0][0] != '-' {
		action = rest[0]
		rest = rest[1:]
	}
	switch action {
	case "register":
		return runDialogRegister(ctx, d, cwd, rest)
	case "heartbeat":
		if len(rest) != 1 {
			return fmt.Errorf("session heartbeat: 세션 ID 인자가 필요합니다")
		}
		cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
		defer cancel()
		res, err := d.Board.TouchAgentSessionContext(cmdCtx, rest[0])
		return printResult(res, err)
	case "close":
		if len(rest) != 1 {
			return fmt.Errorf("dialog close: 세션 ID 인자가 필요합니다")
		}
		cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
		defer cancel()
		res, err := d.CallTool(cmdCtx, "a2a_close_session", map[string]any{"session_id": rest[0]})
		return printResult(res, err)
	case "list":
		return runDialogList(ctx, d, rest)
	default:
		return fmt.Errorf("session: 알 수 없는 동작입니다(register|heartbeat|list|close): %s", action)
	}
}

func runDialogRegister(ctx context.Context, d *dispatch.Dispatcher, cwd string, rest []string) error {
	fs := flag.NewFlagSet("session register", flag.ContinueOnError)
	agent := fs.String("agent", "", "에이전트 ID (기본: A2A_AGENT_ID)")
	name := fs.String("name", "", "세션 이름 (선택, 같은 레포의 여러 창을 구분할 때 사용)")
	session := fs.String("session", "", "기존 세션 ID (생략하면 같은 에이전트·작업 폴더·이름의 열린 세션 재사용 또는 새 발급)")
	workDir := fs.String("cwd", cwd, "창의 작업 폴더 또는 레포 경로")
	workspace := fs.String("workspace", "", "창의 작업 폴더 (-cwd 별칭)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	agentID := *agent
	if agentID == "" {
		agentID = os.Getenv("A2A_AGENT_ID")
	}
	if agentID == "" {
		return fmt.Errorf("session register: -agent 또는 A2A_AGENT_ID 가 필요합니다")
	}
	ws := *workDir
	if explicitFlag(fs, "workspace", *workspace) != "" {
		ws = *workspace
	}
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_register_session", map[string]any{
		"agent_id":   agentID,
		"name":       *name,
		"session_id": *session,
		"workspace":  ws,
	})
	return printResult(res, err)
}

func runDialogList(ctx context.Context, d *dispatch.Dispatcher, rest []string) error {
	fs := flag.NewFlagSet("session list", flag.ContinueOnError)
	includeClosed := fs.Bool("all", false, "닫힌 세션 포함")
	aliveOnly := fs.Bool("alive", false, "heartbeat 기준 살아 있는 세션만 조회(#89)")
	agent := fs.String("agent", "", "특정 에이전트 세션만 조회")
	cwdFilter := fs.String("cwd", "", "이 경로(또는 같은 git toplevel)에서 작업 중인 세션만 조회(#89)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_list_sessions", map[string]any{
		"include_closed": *includeClosed,
		"alive_only":     *aliveOnly,
		"agent_id":       *agent,
		"cwd":            *cwdFilter,
	})
	return printResult(res, err)
}
