package identity

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIssueRotateRevokeSingleAgentIsolation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "credentials.json")
	expires := time.Now().Add(time.Hour).UTC().Truncate(time.Second)

	codexIssued, err := IssueFile(path, "codex", "sess-1", RoleAgent, expires)
	if err != nil {
		t.Fatalf("IssueFile codex: %v", err)
	}
	agyIssued, err := IssueFile(path, "agy", "sess-1", RoleAgent, expires)
	if err != nil {
		t.Fatalf("IssueFile agy: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("credentials file mode = %o, want 0600", perm)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), codexIssued.Token) || strings.Contains(string(raw), agyIssued.Token) {
		t.Fatal("raw bearer token leaked into credentials file")
	}

	rotatedCred, err := RotateFile(path, "codex", "sess-1", RoleAgent, expires.Add(time.Hour))
	if err != nil {
		t.Fatalf("RotateFile codex: %v", err)
	}
	reg, err := LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, ok := reg.Authenticate(codexIssued.Token, now); ok {
		t.Fatal("rotated-out codex token must be rejected")
	}
	if got, ok := reg.Authenticate(rotatedCred.Token, now); !ok || got.AgentID != "codex" || got.SessionID != "sess-1" {
		t.Fatalf("new codex token auth = %+v (%t), want codex/sess-1", got, ok)
	}
	if _, ok := reg.Authenticate(agyIssued.Token, now); !ok {
		t.Fatal("unaffected agy token must remain valid after codex rotation")
	}

	count, err := RevokeFile(path, "codex", "")
	if err != nil || count != 1 {
		t.Fatalf("RevokeFile codex = %d, %v; want 1, nil", count, err)
	}
	reg, err = LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Authenticate(rotatedCred.Token, now); ok {
		t.Fatal("revoked codex token must be rejected")
	}
	if _, ok := reg.Authenticate(agyIssued.Token, now); !ok {
		t.Fatal("revoking codex must not revoke agy")
	}
	entries, err := ListFile(path)
	if err != nil || len(entries) != 3 {
		t.Fatalf("ListFile = %+v, %v; want 3 entries", entries, err)
	}
}
