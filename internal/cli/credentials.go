package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
	"github.com/LeeYudok/dok3orchestrator/internal/identity"
)

func runCredentialsCmd(ctx context.Context, d *dispatch.Dispatcher, rest []string) error {
	if len(rest) == 0 {
		return fmt.Errorf("credentials 서브커맨드가 필요합니다 (issue | rotate | revoke | list)")
	}
	sub := rest[0]
	fs := flag.NewFlagSet("credentials "+sub, flag.ContinueOnError)
	file := fs.String("file", os.Getenv(identity.CredentialsFileEnv), "자격증명 레지스트리 파일 경로")
	agent := fs.String("agent", "", "대상 에이전트 ID (또는 user)")
	session := fs.String("session", "", "세션 ID")
	role := fs.String("role", string(identity.RoleAgent), "역할 (agent | admin)")
	ttl := fs.Duration("ttl", 24*time.Hour, "유효 기간 (예: 24h, 720h)")
	if err := fs.Parse(rest[1:]); err != nil {
		return err
	}
	if *file == "" {
		return fmt.Errorf("credentials %s: -file 또는 %s 가 필요합니다", sub, identity.CredentialsFileEnv)
	}
	actor, sessionID := credentialActor(ctx, d)
	switch sub {
	case "issue":
		if *ttl <= 0 {
			return fmt.Errorf("credentials issue: ttl 은 0보다 커야 합니다")
		}
		issued, err := identity.IssueFile(*file, *agent, *session, identity.Role(*role), time.Now().Add(*ttl))
		recordCredentialAudit(d, "credential.issue", actor, sessionID, *agent, err)
		return printResult(issued, err)
	case "rotate":
		if *ttl <= 0 {
			return fmt.Errorf("credentials rotate: ttl 은 0보다 커야 합니다")
		}
		issued, err := identity.RotateFile(*file, *agent, *session, identity.Role(*role), time.Now().Add(*ttl))
		recordCredentialAudit(d, "credential.rotate", actor, sessionID, *agent, err)
		return printResult(issued, err)
	case "revoke":
		count, err := identity.RevokeFile(*file, *agent, *session)
		recordCredentialAudit(d, "credential.revoke", actor, sessionID, *agent, err)
		return printResult(map[string]any{"agent_id": *agent, "session_id": *session, "revoked_count": count}, err)
	case "list":
		entries, err := identity.ListFile(*file)
		return printResult(map[string]any{"credentials": entries}, err)
	default:
		return fmt.Errorf("credentials: 알 수 없는 동작 %q (issue | rotate | revoke | list)", sub)
	}
}

func credentialActor(ctx context.Context, d *dispatch.Dispatcher) (string, string) {
	if p, ok := identity.FromContext(ctx); ok {
		return p.AgentID, p.SessionID
	}
	if d != nil && d.Caller != "" {
		return d.Caller, ""
	}
	return "user", ""
}

func recordCredentialAudit(d *dispatch.Dispatcher, event, actor, sessionID, target string, err error) {
	if d == nil || d.Board == nil {
		return
	}
	outcome, reason := "allowed", ""
	if err != nil {
		outcome, reason = "denied", err.Error()
	}
	_ = d.Board.RecordAudit(board.AuditEntry{
		Event: event, Actor: actor, SessionID: sessionID, Target: target, Outcome: outcome, Reason: reason,
	})
}
