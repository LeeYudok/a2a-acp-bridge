// Package cli 는 dok3orchestrator 서브커맨드와 플래그를 해석해 Dispatcher 를 호출한다.
package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/a2a"
	"github.com/LeeYudok/dok3orchestrator/internal/acp"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
	"github.com/LeeYudok/dok3orchestrator/internal/mcp"
)

const defaultCommandTimeout = 3 * time.Minute

const usage = "서브커맨드가 필요합니다 (mcp | serve-a2a | cards | ask-agent | ask-group | group | checkpoint | restore | cleanup-worktree | ask-agy | agy-sessions | ask-codex | ask-claude | sessions | cancel | set-mode | set-model | close | send | msg-template | prompt-template | inbox | wait | session | dialog | coord | pool | role | queue | watch | recover)"

// Run 은 os.Args[1:] 를 받아 서브커맨드를 실행한다
func Run(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("%s", usage)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("현재 디렉터리 확인 실패: %w", err)
	}
	storePath, err := board.DefaultPath()
	if err != nil {
		return err
	}
	d := &dispatch.Dispatcher{
		Board:         board.New(storePath),
		Pool:          acp.NewSessionPool(nil),
		DefaultCwd:    cwd,
		Caller:        os.Getenv("A2A_AGENT_ID"),
		CallerSession: os.Getenv("A2A_SESSION_ID"),
		PoolActor:     os.Getenv("A2A_AGENT_ID"),
	}
	defer d.Close()

	return dispatchSubcommand(context.Background(), d, cwd, args[0], args[1:])
}

func dispatchSubcommand(ctx context.Context, d *dispatch.Dispatcher, cwd, sub string, rest []string) error {
	switch sub {
	case "prompt-template":
		return runPromptTemplateCmd(rest)
	case "mcp":
		if os.Getenv("A2A_RECOVER_JOBS") == "1" {
			watchRecover(d, defaultRecoverInterval)
		}
		return mcp.Serve(ctx, d, os.Stdin, os.Stdout)
	case "recover":
		rep, err := d.RecoverJobs()
		return printResult(rep, err)
	case "serve-a2a":
		return runServeCmd(d, rest)
	case "cards":
		return runCardsCmd(ctx, d, rest)
	case "ask-group":
		return runGroupCmd(ctx, d, cwd, rest)
	case "group", "checkpoint", "restore", "cleanup-worktree":
		return runWorkflowCmd(ctx, d, sub, rest)
	case "ask-agent":
		return runAskAgentCmd(ctx, d, cwd, rest)
	case "ask-agy":
		return runAskAgyCmd(ctx, d, cwd, rest)
	case "agy-sessions":
		return runAgySessionsCmd(ctx, d.Pool, cwd, rest)
	case "ask-codex":
		return runAskCodexCmd(ctx, d, cwd, rest)
	case "ask-claude":
		return runAskClaudeCmd(ctx, d, cwd, rest)
	case "sessions", "status", "cancel", "set-mode", "set-model", "close":
		return runSessionCtrlCmd(ctx, d, cwd, sub, rest)
	case "send":
		return runSendCmd(ctx, d, rest)
	case "msg-template":
		return runMsgTemplateCmd(rest)
	case "inbox":
		return runInboxCmd(ctx, d, rest)
	case "wait":
		return runWaitCmd(ctx, d, rest)
	case "session", "dialog":
		return runDialogCmd(ctx, d, cwd, rest)
	case "watch":
		return runWatchCmd(ctx, d, rest)
	case "role":
		return runRoleCmd(ctx, d, rest)
	case "pool":
		return runPoolCmd(ctx, d, rest)
	case "queue":
		return runQueueCmd(ctx, d, cwd, rest)
	case "coord":
		return runCoordCmd(ctx, d, rest)
	default:
		return fmt.Errorf("알 수 없는 서브커맨드: %s", sub)
	}
}

func runCardsCmd(ctx context.Context, d *dispatch.Dispatcher, rest []string) error {
	fs := flag.NewFlagSet("cards", flag.ContinueOnError)
	cwd := fs.String("cwd", "", "이 경로(또는 같은 git toplevel)에서 작업 중인 살아 있는 대화형 세션만 조회(#89)")
	agent := fs.String("agent", "", "특정 에이전트의 살아 있는 대화형 세션만 조회(#89)")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
	defer cancel()
	res, err := d.CallTool(cmdCtx, "a2a_discover_agents", map[string]any{
		"cwd":      *cwd,
		"agent_id": *agent,
	})
	return printResult(res, err)
}

func runServeCmd(d *dispatch.Dispatcher, rest []string) error {
	fs := flag.NewFlagSet("serve-a2a", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:8765", "HTTP 리슨 주소")
	every := fs.Duration("recover-interval", defaultRecoverInterval, "주인 잃은 작업을 넘겨받는 감시 주기")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if *every < minRecoverInterval {
		return fmt.Errorf("serve-a2a: -recover-interval 은 %s 이상이어야 합니다: %s", minRecoverInterval, *every)
	}
	return a2a.ListenAndServe(d, *addr, func() { watchRecover(d, *every) })
}

func withCommandTimeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc, error) {
	if d <= 0 {
		return nil, nil, fmt.Errorf("timeout은 0보다 커야 합니다: %s", d)
	}
	ctx, cancel := context.WithTimeout(parent, d)
	return ctx, cancel, nil
}

func resolveWorkDir(flagVal, fallback string) string {
	if flagVal != "" {
		return flagVal
	}
	return fallback
}

// explicitFlag 는 플래그를 명령줄에서 직접 줬을 때만 값을 돌려준다. 안 줬으면 빈 문자열이다.
// 위임 cwd 를 비워 두면 dispatch 가 명명 세션에 저장된 디렉터리, 그다음 현재 디렉터리를 쓴다.
func explicitFlag(fs *flag.FlagSet, name, val string) string {
	set := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	if set {
		return val
	}
	return ""
}

func printResult(v any, err error) error {
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("JSON 출력 실패: %w", err)
	}
	fmt.Println(string(b))
	return nil
}
