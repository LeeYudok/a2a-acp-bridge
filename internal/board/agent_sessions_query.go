package board

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// AgentSessionInput 은 대화형 세션 등록·갱신 입력이다(#89·#91).
type AgentSessionInput struct {
	SessionID string
	Agent     string
	Name      string
	Workspace string
}

// AgentSessionFilter 는 대화형 세션 조회 조건이다(#89).
type AgentSessionFilter struct {
	IncludeClosed bool
	AliveOnly     bool
	Agent         string
	Cwd           string
	Now           time.Time
	TTL           time.Duration
}

// RegisterAgentSessionInputContext 는 이름·작업 폴더·레포 루트·heartbeat 를 포함해 대화형 세션을 등록한다(#89).
// session_id 가 이미 다른 에이전트에 속하면 ErrAgentSessionOwnerMismatch 로 거절한다.
func (b *Board) RegisterAgentSessionInputContext(ctx context.Context, in AgentSessionInput) (AgentSession, error) {
	agentID := strings.TrimSpace(in.Agent)
	if agentID == "" || agentID == "user" || !isValidSlug(agentID) {
		return AgentSession{}, fmt.Errorf("a2a_register_session: agent_id 는 %w", ErrInvalidAgentID)
	}
	sessionID := strings.TrimSpace(in.SessionID)
	name := strings.TrimSpace(in.Name)
	workspace := strings.TrimSpace(in.Workspace)
	if workspace != "" {
		workspace = filepath.Clean(workspace)
	}
	repoRoot := resolveRepoRoot(workspace)

	var out AgentSession
	err := b.withLock(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		st, err := b.load()
		if err != nil {
			return err
		}
		now := nowSeconds()
		if updated, handled, err := updateExistingAgentSession(&st, sessionID, agentID, name, workspace, repoRoot, now); err != nil {
			return err
		} else if handled {
			if err := b.save(st); err != nil {
				return err
			}
			out = updated
			return nil
		}
		created := AgentSession{
			SessionID:  sessionID,
			Agent:      agentID,
			Name:       name,
			Workspace:  workspace,
			RepoRoot:   repoRoot,
			CreatedAt:  now,
			UpdatedAt:  now,
			LastSeenAt: now,
		}
		if created.SessionID == "" {
			if created.SessionID, err = newID("sess"); err != nil {
				return err
			}
		}
		st.AgentSessions = append(st.AgentSessions, created)
		if err := b.save(st); err != nil {
			return err
		}
		out = created
		return nil
	})
	return out, err
}

func updateExistingAgentSession(st *boardState, sessionID, agentID, name, workspace, repoRoot string, now float64) (AgentSession, bool, error) {
	if sessionID != "" {
		for i := range st.AgentSessions {
			s := &st.AgentSessions[i]
			if s.SessionID != sessionID {
				continue
			}
			if s.Agent != agentID {
				return AgentSession{}, false, fmt.Errorf("a2a_register_session: %s (%s != %s): %w", sessionID, s.Agent, agentID, ErrAgentSessionOwnerMismatch)
			}
			if name != "" {
				s.Name = name
			}
			if workspace != "" {
				s.Workspace = workspace
				s.RepoRoot = repoRoot
			}
			s.Closed = false
			s.UpdatedAt = now
			s.LastSeenAt = now
			return *s, true, nil
		}
		return AgentSession{}, false, nil
	}
	for i := range st.AgentSessions {
		s := &st.AgentSessions[i]
		if s.Closed || s.Agent != agentID || s.Workspace != workspace || s.Name != name {
			continue
		}
		if repoRoot != "" {
			s.RepoRoot = repoRoot
		}
		s.UpdatedAt = now
		s.LastSeenAt = now
		return *s, true, nil
	}
	return AgentSession{}, false, nil
}

// ResolveAgentSession 은 열린 대화형 세션을 ID로 찾는다(#89).
func (b *Board) ResolveAgentSession(sessionID string) (AgentSession, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return AgentSession{}, fmt.Errorf("대화형 세션 ID 가 필요합니다: %w", ErrAgentSessionNotFound)
	}
	var out AgentSession
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		for _, s := range st.AgentSessions {
			if s.Closed || s.SessionID != sessionID {
				continue
			}
			out = s
			return nil
		}
		return fmt.Errorf("%s: %w", sessionID, ErrAgentSessionNotFound)
	})
	return out, err
}

// IsAgentSessionAlive 는 마지막 heartbeat(없으면 UpdatedAt)가 ttl 이내인 열린 세션인지 판정한다(#89).
func IsAgentSessionAlive(s AgentSession, now time.Time, ttl time.Duration) bool {
	if s.Closed {
		return false
	}
	if ttl <= 0 {
		ttl = DefaultAgentSessionTTL
	}
	last := s.LastSeenAt
	if last == 0 {
		last = s.UpdatedAt
	}
	if last <= 0 {
		return false
	}
	return float64(now.UnixNano())/1e9-last <= ttl.Seconds()
}

// ListAgentSessionsFiltered 는 닫힘·생존(heartbeat)·에이전트·cwd(또는 git toplevel) 조건으로 세션을 조회한다(#89).
func (b *Board) ListAgentSessionsFiltered(f AgentSessionFilter) ([]AgentSession, error) {
	now := f.Now
	if now.IsZero() {
		now = time.Now()
	}
	ttl := f.TTL
	if ttl <= 0 {
		ttl = DefaultAgentSessionTTL
	}
	agentFilter := strings.TrimSpace(f.Agent)
	cwdFilter := normalizeSessionPath(f.Cwd)
	cwdRoot := resolveRepoRoot(cwdFilter)

	var raw []AgentSession
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		raw = append(raw, st.AgentSessions...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := []AgentSession{}
	for _, s := range raw {
		if !f.IncludeClosed && s.Closed {
			continue
		}
		if f.AliveOnly && !IsAgentSessionAlive(s, now, ttl) {
			continue
		}
		if agentFilter != "" && s.Agent != agentFilter {
			continue
		}
		if cwdFilter != "" && !matchesSessionCwd(s, cwdFilter, cwdRoot) {
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

func matchesSessionCwd(s AgentSession, normFilter, filterRoot string) bool {
	ws := normalizeSessionPath(s.Workspace)
	if ws != "" && ws == normFilter {
		return true
	}
	if filterRoot == "" {
		return false
	}
	sessRoot := normalizeSessionPath(s.RepoRoot)
	if sessRoot == "" && ws != "" {
		sessRoot = resolveRepoRoot(ws)
	}
	return sessRoot != "" && sessRoot == filterRoot
}

func normalizeSessionPath(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	cleaned := filepath.Clean(dir)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved)
	}
	return cleaned
}

func resolveRepoRoot(dir string) string {
	norm := normalizeSessionPath(dir)
	if norm == "" {
		return ""
	}
	info, err := os.Stat(norm)
	if err != nil || !info.IsDir() {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-c", "core.hooksPath="+os.DevNull, "-C", norm, "rev-parse", "--show-toplevel")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return normalizeSessionPath(strings.TrimSpace(string(out)))
}
