package board

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAgentRolePermissionsAndValidation(t *testing.T) {
	b := New(filepath.Join(t.TempDir(), "board.json"))
	if _, err := b.ClaimCoordinator("claude", 0, time.Minute, "", nil, false); err != nil {
		t.Fatal(err)
	}
	for _, actor := range []string{"", "codex"} {
		if _, err := b.SetAgentRole(actor, "codex", "review"); !errors.Is(err, ErrRoleForbidden) {
			t.Errorf("unauthorized set by %q: %v", actor, err)
		}
	}
	for _, label := range []string{"two\nlines", "control\x00", "line\u2028break", strings.Repeat("한", 121)} {
		if _, err := b.SetAgentRole("user", "codex", label); err == nil {
			t.Errorf("accepted invalid role %q", label)
		}
	}
	got, err := b.SetAgentRole("claude", "codex", strings.Repeat("한", 120))
	if err != nil || got["codex"].UpdatedBy != "claude" || got["codex"].UpdatedAt == "" {
		t.Fatalf("set result = %v, %v", got, err)
	}
	got, err = b.SetAgentRole("user", "codex", "")
	if err != nil || len(got) != 0 {
		t.Fatalf("clear result = %v, %v", got, err)
	}
}

func TestAgentRolesConcurrentWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.json")
	var writers sync.WaitGroup
	for i := 0; i < 12; i++ {
		writers.Add(1)
		go func() {
			defer writers.Done()
			id := fmt.Sprintf("worker-%d", i)
			if _, err := New(path).SetAgentRole("user", id, id); err != nil {
				t.Errorf("set %s: %v", id, err)
			}
		}()
	}
	writers.Wait()
	roles, err := New(path).AgentRoles()
	if err != nil || len(roles) != 12 {
		t.Fatalf("roles = %v, %v", roles, err)
	}
}
