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
	"github.com/LeeYudok/dok3orchestrator/internal/identity"
	"github.com/LeeYudok/dok3orchestrator/internal/mcp"
)

const defaultCommandTimeout = 3 * time.Minute

const usage = "서브커맨드가 필요합니다 (mcp | serve-a2a | cards | ask-agent | ask-group | group | checkpoint | restore | cleanup-worktree | ask-agy | agy-sessions | ask-codex | ask-claude | ask-work | rollcall | sessions | cancel | set-mode | set-model | close | send | msg-template | prompt-template | inbox | wait | dialog | coord | handoff | pool | role | queue | credentials | audit | watch | recover)"

// Run 은 os.Args[1:] 를 받아 서브커맨드를 실행한다
func Run(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("%s", usage)
	}
	ctx := context.Background()
	var strictPrincipal identity.Principal
	var strictMode bool
	if args[0] != "serve-a2a" {
		principal, reg, strict, err := identity.FromEnvironmentWithRegistry()
		if err != nil {
			recordCLIAuthAudit("auth.denied", "anonymous", "", "cli:"+args[0], err.Error())
			return err
		}
		if strict {
			strictMode = true
			strictPrincipal = principal
			if principal.Role != identity.RoleAdmin && args[0] != "mcp" {
				recordCLIAuthAudit("authz.denied", principal.AgentID, principal.SessionID, "cli:"+args[0], "direct CLI denied in strict mode")
				return dispatch.ErrToolForbidden
			}
			ctx = identity.WithRegistry(identity.WithPrincipal(ctx, principal), reg)
		}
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
		Board:      board.New(storePath),
		Pool:       acp.NewSessionPool(nil),
		DefaultCwd: cwd,
		Caller:     os.Getenv("A2A_AGENT_ID"),
		PoolActor:  os.Getenv("A2A_AGENT_ID"),
	}
	if strictMode && strictPrincipal.Role == identity.RoleAdmin {
		d.Caller = strictPrincipal.AgentID
		d.PoolActor = strictPrincipal.AgentID
	}
	defer d.Close()

	return dispatchSubcommand(ctx, d, cwd, args[0], args[1:])
}

func recordCLIAuthAudit(event, actor, sessionID, target, reason string) {
	storePath, err := board.DefaultPath()
	if err != nil {
		return
	}
	_ = board.New(storePath).RecordAudit(board.AuditEntry{
		Event: event, Actor: actor, SessionID: sessionID, Target: target, Outcome: "denied", Reason: reason,
	})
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
		cmdCtx, cancel := context.WithTimeout(ctx, defaultCommandTimeout)
		defer cancel()
		res, err := d.CallTool(cmdCtx, "a2a_discover_agents", map[string]any{})
		return printResult(res, err)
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
	case "ask-work":
		return runAskWorkCmd(ctx, d, cwd, rest)
	case "rollcall":
		return runRollcallCmd(ctx, d, rest)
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
	case "session":
		return runDialogCmd(ctx, d, cwd, rest)
	case "dialog":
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
	case "handoff":
		return runHandoffCmd(ctx, d, rest)
	case "credentials":
		return runCredentialsCmd(ctx, d, rest)
	case "audit":
		return runAuditCmd(d, rest)
	default:
		return fmt.Errorf("알 수 없는 서브커맨드: %s", sub)
	}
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
