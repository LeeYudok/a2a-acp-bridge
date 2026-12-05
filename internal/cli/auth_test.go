package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
	"github.com/LeeYudok/dok3orchestrator/internal/identity"
)

func TestStrictAgentCLIRejectsDirectCommandsAndAdminCanManageCredentials(t *testing.T) {
	dir := t.TempDir()
	credPath := filepath.Join(dir, "credentials.json")
	boardPath := filepath.Join(dir, "a2a_board.json")
	exp := time.Now().Add(time.Hour)

	agentCred, err := identity.IssueFile(credPath, "codex", "cli-test", identity.RoleAgent, exp)
	if err != nil {
		t.Fatal(err)
	}
	adminCred, err := identity.IssueFile(credPath, "user", "op-test", identity.RoleAdmin, exp)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("A2A_BRIDGE_STORE", boardPath)
	t.Setenv("A2A_AGENTS_FILE", filepath.Join(dir, "agents.json"))
	t.Setenv(identity.CredentialsFileEnv, credPath)
	t.Setenv(identity.AgentTokenEnv, agentCred.Token)
	t.Setenv("A2A_AGENT_ID", "user") // untrusted legacy identity must not elevate

	for _, cmd := range [][]string{
		{"send", "-to", "agy", "hello"},
		{"coord", "claim", "-expected-term", "0"},
		{"credentials", "list"},
		{"audit"},
	} {
		if err := Run(cmd); !errors.Is(err, dispatch.ErrToolForbidden) {
			t.Fatalf("strict agent CLI %v error = %v, want ErrToolForbidden", cmd, err)
		}
	}

	// Admin credential can use local CLI to issue, rotate, revoke, assign coord, and read audit.
	t.Setenv(identity.AgentTokenEnv, adminCred.Token)
	if err := Run([]string{"credentials", "issue", "-agent", "agy", "-session", "s1", "-ttl", "1h"}); err != nil {
		t.Fatalf("admin credentials issue failed: %v", err)
	}
	if err := Run([]string{"credentials", "rotate", "-agent", "agy", "-session", "s1", "-ttl", "2h"}); err != nil {
		t.Fatalf("admin credentials rotate failed: %v", err)
	}
	if err := Run([]string{"credentials", "revoke", "-agent", "agy", "-session", "s1"}); err != nil {
		t.Fatalf("admin credentials revoke failed: %v", err)
	}
	if err := Run([]string{"coord", "assign", "-to", "codex", "-reason", "operator assign"}); err != nil {
		t.Fatalf("admin coord assign failed: %v", err)
	}
	if err := Run([]string{"audit", "-limit", "20"}); err != nil {
		t.Fatalf("admin audit failed: %v", err)
	}

	b := board.New(boardPath)
	entries, err := b.ReadAudit(100)
	if err != nil || len(entries) < 5 {
		t.Fatalf("expected audit trail entries, got %+v, %v", entries, err)
	}
	rawAudit, err := os.ReadFile(filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawAudit), agentCred.Token) || strings.Contains(string(rawAudit), adminCred.Token) {
		t.Fatal("raw credential token leaked into audit.jsonl")
	}
}
