// Package identity authenticates bearer credentials against an immutable registry.
package identity

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"syscall"
	"time"
)

// MaxRegistrySize bounds credential registry reads.
const MaxRegistrySize = 1 << 20

// Role separates an ordinary agent from a human operator.
type Role string

const (
	RoleAgent Role = "agent"
	RoleAdmin Role = "admin"
)

// Principal is the authenticated identity. It contains no credential material.
type Principal struct {
	AgentID   string
	SessionID string
	Role      Role
}

// EntrySummary exposes non-secret metadata for a registered credential.
type EntrySummary struct {
	AgentID   string    `json:"agent_id"`
	SessionID string    `json:"session_id"`
	Role      Role      `json:"role"`
	ExpiresAt time.Time `json:"expires_at"`
	Revoked   bool      `json:"revoked"`
}

// Registry is an immutable credential snapshot safe to share across requests.
// Replace it with a newly loaded snapshot to apply rotation or revocation.
type Registry struct {
	credentials []credential
}

type credential struct {
	principal Principal
	digest    [sha256.Size]byte
	expiresAt time.Time
	revoked   bool
}

type credentialJSON struct {
	principal Principal
	digest    string
	expiresAt string
	revoked   bool
}

var (
	agentIDPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,23}$`)
	sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
)

// Load reads a JSON object with a credentials array. Every entry must have a
// valid principal, a unique SHA-256 token digest and an explicit expiry.
func Load(src io.Reader) (*Registry, error) {
	decoder := json.NewDecoder(src)
	var records []credentialJSON
	if err := decodeObject(decoder, map[string]any{"credentials": &records}); err != nil {
		return nil, fmt.Errorf("read credential registry: %w", err)
	}
	if records == nil {
		return nil, fmt.Errorf("credential registry requires a credentials array")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, fmt.Errorf("credential registry must contain exactly one JSON object")
	}

	registry := &Registry{credentials: make([]credential, 0, len(records))}
	digests := make(map[[sha256.Size]byte]struct{}, len(records))
	for i, record := range records {
		entry, err := record.validate()
		if err != nil {
			return nil, fmt.Errorf("credential %d: %w", i+1, err)
		}
		if _, exists := digests[entry.digest]; exists {
			return nil, fmt.Errorf("credential %d: duplicate token digest", i+1)
		}
		digests[entry.digest] = struct{}{}
		registry.credentials = append(registry.credentials, entry)
	}
	return registry, nil
}

// LoadFile opens and validates a private regular credential registry. The
// descriptor is opened nonblocking so a replaced path cannot stall callers on
// a FIFO before its file type is checked.
func LoadFile(path string) (*Registry, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("cannot open credentials file")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("credentials file must be a readable regular file without group or other access")
	}
	raw, err := io.ReadAll(io.LimitReader(file, MaxRegistrySize+1))
	if err != nil || len(raw) > MaxRegistrySize {
		return nil, fmt.Errorf("credentials file unreadable or too large")
	}
	registry, err := Load(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("credentials file contains an invalid registry")
	}
	return registry, nil
}

// Authenticate matches a bearer token at the given time and denies expired or
// revoked credentials. Token issuers must use cryptographic randomness.
func (r *Registry) Authenticate(token string, now time.Time) (Principal, bool) {
	if r == nil || now.IsZero() || !validToken(token) {
		return Principal{}, false
	}
	digest := sha256.Sum256([]byte(token))
	match := -1
	for i, candidate := range r.credentials {
		equal := subtle.ConstantTimeCompare(candidate.digest[:], digest[:])
		match = subtle.ConstantTimeSelect(equal, i, match)
	}
	if match < 0 {
		return Principal{}, false
	}
	entry := r.credentials[match]
	if entry.revoked || !now.Before(entry.expiresAt) {
		return Principal{}, false
	}
	return entry.principal, true
}

// HasActiveAgent reports whether agentID holds at least one non-revoked, unexpired agent credential.
func (r *Registry) HasActiveAgent(agentID string, now time.Time) bool {
	if r == nil || now.IsZero() || agentID == "" {
		return false
	}
	for _, entry := range r.credentials {
		if entry.principal.Role == RoleAgent && entry.principal.AgentID == agentID && !entry.revoked && now.Before(entry.expiresAt) {
			return true
		}
	}
	return false
}

// Entries returns non-secret metadata for every credential in the registry.
func (r *Registry) Entries() []EntrySummary {
	if r == nil {
		return []EntrySummary{}
	}
	out := make([]EntrySummary, 0, len(r.credentials))
	for _, entry := range r.credentials {
		out = append(out, EntrySummary{
			AgentID:   entry.principal.AgentID,
			SessionID: entry.principal.SessionID,
			Role:      entry.principal.Role,
			ExpiresAt: entry.expiresAt,
			Revoked:   entry.revoked,
		})
	}
	return out
}

func validToken(token string) bool {
	if len(token) < 32 || len(token) > 1024 {
		return false
	}
	for i := range len(token) {
		if token[i] < '!' || token[i] > '~' {
			return false
		}
	}
	return true
}

func (r *credentialJSON) UnmarshalJSON(data []byte) error {
	return decodeObject(json.NewDecoder(bytes.NewReader(data)), map[string]any{
		"agent_id":     &r.principal.AgentID,
		"session_id":   &r.principal.SessionID,
		"role":         &r.principal.Role,
		"token_sha256": &r.digest,
		"expires_at":   &r.expiresAt,
		"revoked":      &r.revoked,
	})
}

func (r credentialJSON) validate() (credential, error) {
	p := r.principal
	if !agentIDPattern.MatchString(p.AgentID) || !sessionIDPattern.MatchString(p.SessionID) {
		return credential{}, fmt.Errorf("invalid agent or session ID")
	}
	if p.Role != RoleAgent && p.Role != RoleAdmin {
		return credential{}, fmt.Errorf("invalid credential role")
	}
	if (p.AgentID == "user") != (p.Role == RoleAdmin) {
		return credential{}, fmt.Errorf("the user identity is reserved for the admin role")
	}
	expiry, err := time.Parse(time.RFC3339, r.expiresAt)
	if err != nil || expiry.IsZero() {
		return credential{}, fmt.Errorf("expires_at must be a nonzero RFC3339 timestamp")
	}
	digest, err := decodeDigest(r.digest)
	if err != nil {
		return credential{}, err
	}
	return credential{principal: p, digest: digest, expiresAt: expiry, revoked: r.revoked}, nil
}

func decodeDigest(value string) ([sha256.Size]byte, error) {
	var digest [sha256.Size]byte
	if len(value) != hex.EncodedLen(len(digest)) {
		return digest, fmt.Errorf("token_sha256 must encode a SHA-256 digest")
	}
	if _, err := hex.Decode(digest[:], []byte(value)); err != nil || digest == [sha256.Size]byte{} || digest == sha256.Sum256(nil) {
		return digest, fmt.Errorf("invalid token_sha256 digest")
	}
	return digest, nil
}
