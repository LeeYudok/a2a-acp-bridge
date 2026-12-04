package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ErrRoleForbidden indicates that an actor cannot change agent roles.
var ErrRoleForbidden = errors.New("agent roles require the active coordinator or user")

// AgentRole is an operator-assigned label and its last update.
type AgentRole struct {
	Role      string `json:"role"`
	UpdatedAt string `json:"updated_at"`
	UpdatedBy string `json:"updated_by"`
}

func (b *Board) rolesPath() string {
	return filepath.Join(filepath.Dir(b.path), "roles.json")
}

// AgentRoles returns the current role labels.
func (b *Board) AgentRoles() (map[string]AgentRole, error) {
	roles := make(map[string]AgentRole)
	data, err := os.ReadFile(b.rolesPath())
	if errors.Is(err, os.ErrNotExist) {
		return roles, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read agent roles: %w", err)
	}
	if err := json.Unmarshal(data, &roles); err != nil {
		return nil, fmt.Errorf("decode agent roles: %w", err)
	}
	if roles == nil {
		return map[string]AgentRole{}, nil
	}
	return roles, nil
}

// SetAgentRole updates one role. An empty role clears it.
func (b *Board) SetAgentRole(actor, agent, role string) (map[string]AgentRole, error) {
	return b.SetAgentRoleContext(context.Background(), actor, agent, role)
}

// SetAgentRoleContext checks cancellation before committing a role change.
func (b *Board) SetAgentRoleContext(ctx context.Context, actor, agent, role string) (map[string]AgentRole, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !isValidSlug(agent) || agent == "user" {
		return nil, fmt.Errorf("%q: %w", agent, ErrInvalidAgentID)
	}
	if role != "" && !validRole(role) {
		return nil, fmt.Errorf("role must be a single line of 1 to 120 characters without control characters")
	}
	if actor == "" {
		return nil, ErrRoleForbidden
	}
	if actor == "user" {
		return b.writeRole(ctx, actor, agent, role)
	}
	if err := b.ensureCoordMigrated(); err != nil {
		return nil, err
	}
	var roles map[string]AgentRole
	err := b.withCoordLock(func() error {
		lease, _, err := b.loadCoordFile()
		if err != nil {
			return err
		}
		if CoordinatorStatus(lease, time.Now()) != "active" || lease.Leader != actor {
			return ErrRoleForbidden
		}
		roles, err = b.writeRole(ctx, actor, agent, role)
		return err
	})
	return roles, err
}

func validRole(role string) bool {
	return utf8.ValidString(role) && strings.TrimSpace(role) != "" && utf8.RuneCountInString(role) <= 120 &&
		strings.IndexFunc(role, func(r rune) bool {
			return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
		}) == -1
}

func (b *Board) writeRole(ctx context.Context, actor, agent, role string) (map[string]AgentRole, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	unlock, err := lockFile(b.rolesPath())
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	roles, err := b.AgentRoles()
	if err != nil {
		return nil, err
	}
	if role == "" {
		delete(roles, agent)
	} else {
		roles[agent] = AgentRole{Role: role, UpdatedBy: actor, UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	}
	if err := writeAtomicJSONContext(ctx, b.rolesPath(), roles, "agent roles"); err != nil {
		return nil, err
	}
	return roles, nil
}
