package identity

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	agentToken  = "test-only-agent-credential-material"
	adminToken  = "test-only-admin-credential-material"
	rotated     = "test-only-next-credential-material"
	validExpiry = "2030-01-02T03:04:05Z"
)

func record(agent, session string, role Role, token, expiry string, revoked bool) string {
	return fmt.Sprintf(
		`{"agent_id":%q,"session_id":%q,"role":%q,"token_sha256":"%x","expires_at":%q,"revoked":%t}`,
		agent, session, role, sha256.Sum256([]byte(token)), expiry, revoked,
	)
}

func config(records ...string) string {
	return `{"credentials":[` + strings.Join(records, ",") + `]}`
}

func loadRegistry(t *testing.T, document string) *Registry {
	t.Helper()
	r, err := Load(strings.NewReader(document))
	if err != nil {
		t.Fatalf("Load() = %v, want valid registry", err)
	}
	return r
}

func TestAuthenticateDeniesInvalidCredentials(t *testing.T) {
	r := loadRegistry(t, config(
		record("codex", "session.1", RoleAgent, agentToken, validExpiry, false),
		record("user", "session.admin", RoleAdmin, adminToken, validExpiry, false),
		record("codex", "session.2", RoleAgent, rotated, validExpiry, true),
		record("codex", "session.3", RoleAgent, "short", validExpiry, false),
	))
	expiry, err := time.Parse(time.RFC3339, validExpiry)
	if err != nil {
		t.Fatal(err)
	}
	before := expiry.Add(-time.Nanosecond)
	cases := []struct {
		name  string
		token string
		now   time.Time
		want  Principal
	}{
		{"agent", agentToken, before, Principal{"codex", "session.1", RoleAgent}},
		{"admin", adminToken, before, Principal{"user", "session.admin", RoleAdmin}},
		{"expiry boundary", agentToken, expiry, Principal{}},
		{"expired", agentToken, expiry.Add(time.Second), Principal{}},
		{"revoked", rotated, before, Principal{}},
		{"unknown token", strings.Repeat("X", 32), before, Principal{}},
		{"missing token", "", before, Principal{}},
		{"short configured token", "short", before, Principal{}},
		{"digest is not a token", fmt.Sprintf("%x", sha256.Sum256([]byte(agentToken))), before, Principal{}},
		{"token with whitespace", agentToken + " ", before, Principal{}},
		{"invalid clock", agentToken, time.Time{}, Principal{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := r.Authenticate(tc.token, tc.now)
			if got != tc.want || ok != (tc.want != Principal{}) {
				t.Errorf("Authenticate() = %+v, %t, want %+v, %t", got, ok, tc.want, tc.want != Principal{})
			}
		})
	}
}

func TestLoadRejectsInvalidDocuments(t *testing.T) {
	good := record("codex", "session.1", RoleAgent, agentToken, validExpiry, false)
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(agentToken)))
	cases := []struct {
		name     string
		document string
	}{
		{"empty input", ""},
		{"empty object", "{}"},
		{"null registry", "null"},
		{"null credentials", `{"credentials":null}`},
		{"null record", config("null")},
		{"wrong record type", config(`"unexpected"`)},
		{"unknown root key", `{"credentials":[],"extra":true}`},
		{"wrong key case", `{"Credentials":[]}`},
		{"duplicate root key", `{"credentials":[],"credentials":[]}`},
		{"duplicate record key", config(strings.Replace(good, `"role":"agent"`, `"role":"agent","role":"agent"`, 1))},
		{"unknown record key", config(strings.Replace(good, `"role":"agent"`, `"role":"agent","Role":"agent"`, 1))},
		{"wrong revoked type", config(strings.Replace(good, "false", "null", 1))},
		{"extra JSON object", config(good) + "{}"},
		{"trailing malformed text", config(good) + "!"},
		{"bad agent", config(record("not a slug", "sess", RoleAgent, agentToken, validExpiry, false))},
		{"bad session", config(record("codex", "contains/slash", RoleAgent, agentToken, validExpiry, false))},
		{"missing session", config(strings.Replace(good, `"session_id":"session.1",`, "", 1))},
		{"missing role", config(strings.Replace(good, `"role":"agent",`, "", 1))},
		{"unknown role", config(record("codex", "sess", Role("owner"), agentToken, validExpiry, false))},
		{"reserved user slug", config(record("user", "sess", RoleAgent, agentToken, validExpiry, false))},
		{"admin role for agent slug", config(record("codex", "sess", RoleAdmin, agentToken, validExpiry, false))},
		{"bad or missing expiry", config(record("codex", "sess", RoleAgent, agentToken, "", false))},
		{"zero expiry", config(record("codex", "sess", RoleAgent, agentToken, "0001-01-01T00:00:00Z", false))},
		{"plaintext field", config(strings.Replace(good, `"token_sha256"`, `"token"`, 1))},
		{"plaintext value", config(strings.Replace(good, digest, agentToken, 1))},
		{"nonhex digest", config(strings.Replace(good, digest, strings.Repeat("z", 64), 1))},
		{"zero digest", config(strings.Replace(good, digest, strings.Repeat("0", 64), 1))},
		{"digest of empty token", config(record("codex", "sess", RoleAgent, "", validExpiry, false))},
		{"digest reused across principals", config(good, record("claude", "session.2", RoleAgent, agentToken, validExpiry, false))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, err := Load(strings.NewReader(tc.document))
			if err == nil || r != nil {
				t.Fatal("Load() accepted an invalid credential document")
			}
		})
	}
}

func TestReloadRevokesOnlyTheChangedCredential(t *testing.T) {
	now := time.Date(2029, 1, 1, 0, 0, 0, 0, time.UTC)
	old := record("codex", "session.1", RoleAgent, agentToken, validExpiry, false)
	admin := record("user", "session.admin", RoleAdmin, adminToken, validExpiry, false)
	previous := loadRegistry(t, config(old, admin))
	replacement := loadRegistry(t, config(
		record("codex", "session.1", RoleAgent, agentToken, validExpiry, true),
		record("codex", "session.1", RoleAgent, rotated, validExpiry, false),
		admin,
	))
	if _, ok := previous.Authenticate(agentToken, now); !ok {
		t.Fatal("previous snapshot denied the original credential")
	}
	if _, ok := replacement.Authenticate(agentToken, now); ok {
		t.Fatal("replacement snapshot accepted the revoked credential")
	}
	if got, ok := replacement.Authenticate(rotated, now); !ok || got != (Principal{"codex", "session.1", RoleAgent}) {
		t.Errorf("rotated credential = %+v, %t, want the original principal", got, ok)
	}
	if _, ok := replacement.Authenticate(adminToken, now); !ok {
		t.Fatal("replacement snapshot denied the unaffected credential")
	}
}

func TestEmptyRegistryDeniesAll(t *testing.T) {
	now := time.Now()
	if _, ok := loadRegistry(t, config()).Authenticate(agentToken, now); ok {
		t.Fatal("empty configured registry authenticated an agent")
	}
	var missing *Registry
	if _, ok := missing.Authenticate(agentToken, now); ok {
		t.Fatal("nil registry authenticated an agent")
	}
}

func TestPrincipalContextDistinguishesMissingFromExplicitIdentity(t *testing.T) {
	ctx := context.Background()
	if _, ok := FromContext(ctx); ok {
		t.Fatal("empty context has an identity")
	}
	want := Principal{"codex", "session.1", RoleAgent}
	if got, ok := FromContext(WithPrincipal(ctx, want)); !ok || got != want {
		t.Errorf("FromContext() = %+v, %t, want %+v, true", got, ok, want)
	}
	if got, ok := FromContext(WithPrincipal(ctx, Principal{})); !ok || got != (Principal{}) {
		t.Fatal("explicit zero identity must be distinct from an unset identity")
	}
}

func TestHasActiveAgent(t *testing.T) {
	now := time.Date(2029, 1, 1, 0, 0, 0, 0, time.UTC)
	r := loadRegistry(t, config(
		record("codex", "s1", RoleAgent, agentToken, validExpiry, false),
		record("agy", "s2", RoleAgent, rotated, validExpiry, true),
		record("user", "op", RoleAdmin, adminToken, validExpiry, false),
	))
	if !r.HasActiveAgent("codex", now) {
		t.Fatal("expected codex to be active")
	}
	if r.HasActiveAgent("agy", now) {
		t.Fatal("revoked agent must not be active")
	}
	if r.HasActiveAgent("user", now) {
		t.Fatal("admin principal must not count as active agent")
	}
	if r.HasActiveAgent("claude", now) {
		t.Fatal("unregistered agent must not be active")
	}
}
