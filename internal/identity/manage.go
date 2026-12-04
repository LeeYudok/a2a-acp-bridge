package identity

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// IssuedCredential carries a newly issued credential. Token is shown once and never stored.
type IssuedCredential struct {
	AgentID   string    `json:"agent_id"`
	SessionID string    `json:"session_id"`
	Role      Role      `json:"role"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

type storedCredential struct {
	AgentID     string `json:"agent_id"`
	SessionID   string `json:"session_id"`
	Role        Role   `json:"role"`
	TokenSHA256 string `json:"token_sha256"`
	ExpiresAt   string `json:"expires_at"`
	Revoked     bool   `json:"revoked"`
}

type storedRegistry struct {
	Credentials []storedCredential `json:"credentials"`
}

// GenerateToken returns a cryptographically random printable ASCII bearer token.
func GenerateToken() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("generate credential token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf[:]), nil
}

// IssueFile appends a new credential for (agentID, sessionID) to path atomically.
func IssueFile(path, agentID, sessionID string, role Role, expiresAt time.Time) (IssuedCredential, error) {
	return mutateRegistryFile(path, func(reg *Registry) (IssuedCredential, error) {
		entry, issued, err := buildCredential(agentID, sessionID, role, expiresAt)
		if err != nil {
			return IssuedCredential{}, err
		}
		reg.credentials = append(reg.credentials, entry)
		return issued, nil
	})
}

// RotateFile revokes prior active credentials for (agentID, sessionID) and issues a fresh one.
// Other agents and sessions remain unaffected.
func RotateFile(path, agentID, sessionID string, role Role, expiresAt time.Time) (IssuedCredential, error) {
	return mutateRegistryFile(path, func(reg *Registry) (IssuedCredential, error) {
		entry, issued, err := buildCredential(agentID, sessionID, role, expiresAt)
		if err != nil {
			return IssuedCredential{}, err
		}
		for i := range reg.credentials {
			p := reg.credentials[i].principal
			if p.AgentID == agentID && (sessionID == "" || p.SessionID == sessionID) {
				reg.credentials[i].revoked = true
			}
		}
		reg.credentials = append(reg.credentials, entry)
		return issued, nil
	})
}

// RevokeFile marks matching credentials revoked without affecting other agents.
// When sessionID is empty, all credentials for agentID are revoked.
func RevokeFile(path, agentID, sessionID string) (int, error) {
	if !agentIDPattern.MatchString(agentID) {
		return 0, fmt.Errorf("invalid agent ID %q", agentID)
	}
	if sessionID != "" && !sessionIDPattern.MatchString(sessionID) {
		return 0, fmt.Errorf("invalid session ID %q", sessionID)
	}
	reg, err := LoadFile(path)
	if err != nil {
		return 0, err
	}
	revoked := 0
	for i := range reg.credentials {
		p := reg.credentials[i].principal
		if p.AgentID == agentID && (sessionID == "" || p.SessionID == sessionID) && !reg.credentials[i].revoked {
			reg.credentials[i].revoked = true
			revoked++
		}
	}
	if revoked == 0 {
		return 0, fmt.Errorf("no active credential matched agent=%q session=%q", agentID, sessionID)
	}
	if err := saveRegistryFile(path, reg); err != nil {
		return 0, err
	}
	return revoked, nil
}

// ListFile returns non-secret metadata for all entries in path.
func ListFile(path string) ([]EntrySummary, error) {
	reg, err := LoadFile(path)
	if err != nil {
		return nil, err
	}
	return reg.Entries(), nil
}

func mutateRegistryFile(path string, fn func(*Registry) (IssuedCredential, error)) (IssuedCredential, error) {
	reg, err := loadOrInitRegistry(path)
	if err != nil {
		return IssuedCredential{}, err
	}
	issued, err := fn(reg)
	if err != nil {
		return IssuedCredential{}, err
	}
	if err := saveRegistryFile(path, reg); err != nil {
		return IssuedCredential{}, err
	}
	return issued, nil
}

func loadOrInitRegistry(path string) (*Registry, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return &Registry{credentials: []credential{}}, nil
	}
	return LoadFile(path)
}

func buildCredential(agentID, sessionID string, role Role, expiresAt time.Time) (credential, IssuedCredential, error) {
	token, err := GenerateToken()
	if err != nil {
		return credential{}, IssuedCredential{}, err
	}
	expiry := expiresAt.UTC()
	digest := sha256.Sum256([]byte(token))
	raw := credentialJSON{
		principal: Principal{AgentID: agentID, SessionID: sessionID, Role: role},
		digest:    hex.EncodeToString(digest[:]),
		expiresAt: expiry.Format(time.RFC3339),
	}
	entry, err := raw.validate()
	if err != nil {
		return credential{}, IssuedCredential{}, err
	}
	return entry, IssuedCredential{
		AgentID: agentID, SessionID: sessionID, Role: role, Token: token, ExpiresAt: expiry,
	}, nil
}

func saveRegistryFile(path string, reg *Registry) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create credentials directory: %w", err)
	}
	doc := storedRegistry{Credentials: make([]storedCredential, 0, len(reg.credentials))}
	for _, entry := range reg.credentials {
		doc.Credentials = append(doc.Credentials, storedCredential{
			AgentID:     entry.principal.AgentID,
			SessionID:   entry.principal.SessionID,
			Role:        entry.principal.Role,
			TokenSHA256: hex.EncodeToString(entry.digest[:]),
			ExpiresAt:   entry.expiresAt.UTC().Format(time.RFC3339),
			Revoked:     entry.revoked,
		})
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("encode credential registry: %w", err)
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp.*")
	if err != nil {
		return fmt.Errorf("create temp credentials file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp credentials file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp credentials file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp credentials file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace credentials file: %w", err)
	}
	cleanup = false
	return nil
}
