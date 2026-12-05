package board

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAuditLogPermissionsAndSanitization(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	b := New(filepath.Join(dir, "a2a_board.json"))
	if err := b.RecordAudit(AuditEntry{
		Event:     "coord.handoff.accept",
		Actor:     "agy",
		SessionID: "sess-1",
		Target:    "agy",
		Outcome:   "allowed",
		Term:      3,
		Reason:    "approved\nmultiline",
	}); err != nil {
		t.Fatal(err)
	}
	entries, err := b.ReadAudit(10)
	if err != nil || len(entries) != 1 {
		t.Fatalf("ReadAudit = %+v, %v; want 1 entry", entries, err)
	}
	if entries[0].Event != "coord.handoff.accept" || entries[0].Term != 3 || strings.Contains(entries[0].Reason, "\n") {
		t.Fatalf("sanitized entry = %+v", entries[0])
	}
	info, err := os.Stat(b.auditPath())
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("audit.jsonl mode = %04o, want 0600", info.Mode().Perm())
	}
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm()&0o077 != 0 {
		t.Fatalf("state dir mode = %04o, want owner-only", dirInfo.Mode().Perm())
	}
}

func TestCheckPrivatePermissionsRejectsPermissiveStorage(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b := New(filepath.Join(dir, "a2a_board.json"))
	if _, err := b.SendMessage("codex", "agy", "hello", "chat", ""); err != nil {
		t.Fatal(err)
	}
	if err := b.CheckPrivatePermissions(); err != nil {
		t.Fatalf("CheckPrivatePermissions on private files = %v, want nil", err)
	}
	if err := os.Chmod(b.path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := b.CheckPrivatePermissions(); !errors.Is(err, ErrInsecureStorage) {
		t.Fatalf("CheckPrivatePermissions on 0644 board = %v, want ErrInsecureStorage", err)
	}
	if err := os.Chmod(b.path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := b.CheckPrivatePermissions(); !errors.Is(err, ErrInsecureStorage) {
		t.Fatalf("CheckPrivatePermissions on 0755 dir = %v, want ErrInsecureStorage", err)
	}
}
