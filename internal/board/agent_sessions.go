package board

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// ErrAgentSessionNotFound 는 등록되지 않은 대화형 세션 ID로 갱신·종료를 요청했을 때 반환한다
var ErrAgentSessionNotFound = fmt.Errorf("대화형 세션을 찾을 수 없음: %w", ErrSessionNotFound)

// 대화형 세션 대기 도구(a2a_wait_message)의 기본값과 폴링 주기(#91).
// 보드 파일 폴링이라 메시지 도착 시각이 아니라 다음 주기에 깨어난다.
const (
	DefaultWaitTimeout = 30 * time.Second
	MaxWaitTimeout     = 10 * time.Minute
	waitPollInterval   = 200 * time.Millisecond
)

// AgentSession 은 사용자가 열어 둔 대화형 에이전트 창 하나다(#91).
// 대화형 창은 프로세스가 아니라 세션 단위로 살아 있으므로, 보드에는 세션 ID·에이전트·작업 폴더만 남긴다.
type AgentSession struct {
	SessionID  string  `json:"session_id"`
	Agent      string  `json:"agent"`
	Workspace  string  `json:"workspace,omitempty"`
	CreatedAt  float64 `json:"created_at"`
	UpdatedAt  float64 `json:"updated_at"`
	Closed     bool    `json:"closed,omitempty"`
	LastSeenAt float64 `json:"last_seen_at,omitempty"`
}

// RegisterAgentSession 은 대화형 세션을 등록하거나 갱신한다.
// session_id 가 비어 있으면 새로 만들고, 같은 session_id 가 있으면 에이전트·작업 폴더를 덮어쓴다.
// 같은 에이전트·같은 작업 폴더에 열린 세션은 하나로 본다(창을 다시 열어도 새 대기 도구를 띄우지 않게).
func (b *Board) RegisterAgentSession(sessionID, agentID, workspace string) (AgentSession, error) {
	return b.RegisterAgentSessionContext(context.Background(), sessionID, agentID, workspace)
}

// RegisterAgentSessionContext 는 취소 확인 뒤 대화형 세션을 등록한다
func (b *Board) RegisterAgentSessionContext(ctx context.Context, sessionID, agentID, workspace string) (AgentSession, error) {
	agentID = strings.TrimSpace(agentID)
	if agentID == "" || agentID == "user" || !isValidSlug(agentID) {
		return AgentSession{}, fmt.Errorf("a2a_register_session: agent_id 는 %w", ErrInvalidAgentID)
	}
	workspace = strings.TrimSpace(workspace)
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
		// 같은 세션 ID 가 있으면 그 자리에서 갱신한다.
		for i := range st.AgentSessions {
			s := &st.AgentSessions[i]
			if sessionID == "" || s.SessionID != sessionID {
				continue
			}
			s.Agent = agentID
			if workspace != "" {
				s.Workspace = workspace
			}
			s.Closed = false
			s.UpdatedAt = now
			if err := b.save(st); err != nil {
				return err
			}
			out = *s
			return nil
		}
		// 세션 ID 없이 다시 등록하면 같은 에이전트·작업 폴더의 열린 세션을 재사용한다.
		if sessionID == "" {
			for i := range st.AgentSessions {
				s := &st.AgentSessions[i]
				if s.Closed || s.Agent != agentID || s.Workspace != workspace {
					continue
				}
				s.UpdatedAt = now
				if err := b.save(st); err != nil {
					return err
				}
				out = *s
				return nil
			}
		}
		created := AgentSession{SessionID: sessionID, Agent: agentID, Workspace: workspace, CreatedAt: now, UpdatedAt: now}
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

// TouchAgentSession 은 세션의 마지막 활동 시각을 갱신한다. 대기 도구가 주기적으로 부른다.
func (b *Board) TouchAgentSession(sessionID string) (AgentSession, error) {
	return b.TouchAgentSessionContext(context.Background(), sessionID)
}

// TouchAgentSessionContext 는 취소 확인 뒤 세션 활동 시각을 갱신한다
func (b *Board) TouchAgentSessionContext(ctx context.Context, sessionID string) (AgentSession, error) {
	if sessionID == "" {
		return AgentSession{}, fmt.Errorf("대화형 세션 ID 가 필요합니다: %w", ErrSessionNotFound)
	}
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
		for i := range st.AgentSessions {
			s := &st.AgentSessions[i]
			if s.SessionID != sessionID {
				continue
			}
			s.UpdatedAt = now
			s.LastSeenAt = now
			if err := b.save(st); err != nil {
				return err
			}
			out = *s
			return nil
		}
		return fmt.Errorf("%s: %w", sessionID, ErrAgentSessionNotFound)
	})
	return out, err
}

// CloseAgentSession 은 대화형 세션을 닫힘 처리한다
func (b *Board) CloseAgentSession(sessionID string) (AgentSession, error) {
	var out AgentSession
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		now := nowSeconds()
		for i := range st.AgentSessions {
			s := &st.AgentSessions[i]
			if s.SessionID != sessionID {
				continue
			}
			s.Closed = true
			s.UpdatedAt = now
			if err := b.save(st); err != nil {
				return err
			}
			out = *s
			return nil
		}
		return fmt.Errorf("%s: %w", sessionID, ErrAgentSessionNotFound)
	})
	return out, err
}

// ListAgentSessions 는 대화형 세션 목록을 돌려준다. 세션 ID는 모니터에 노출하지 않는다(#91).
func (b *Board) ListAgentSessions(includeClosed bool) ([]AgentSession, error) {
	var out []AgentSession
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		out = []AgentSession{}
		for _, s := range st.AgentSessions {
			if !includeClosed && s.Closed {
				continue
			}
			out = append(out, s)
		}
		return nil
	})
	return out, err
}

// WaitMessages 는 대상 앞으로 온 메시지가 생길 때까지 timeout 동안 보드를 폴링한다(#91).
// sessionID 가 있으면 그 세션 앞으로 온 메시지(또는 세션이 없던 시절의 같은 에이전트 앞 메시지)를,
// sessionID 가 없으면 agentID 앞 메시지를 고른다. markRead 가 false 면 읽음 처리하지 않는다.
//
// 부작용: 세션을 등록한 뒤라면(이름 있는 대화형 창) 매 주기 마지막 활동 시각을 갱신한다.
func (b *Board) WaitMessages(ctx context.Context, sessionID, agentID string, unreadOnly, markRead bool, limit int, timeout time.Duration) (Inbox, error) {
	if sessionID == "" && agentID == "" {
		return Inbox{}, fmt.Errorf("a2a_wait_message: session_id 또는 agent_id 가 필요합니다")
	}
	if timeout < 0 {
		return Inbox{}, fmt.Errorf("a2a_wait_message: timeout 은 0 이상이어야 합니다: %s", timeout)
	}
	// 등록된 세션이면 대기 중임을 남긴다. 등록 전 세션이어도 대기 자체는 허용한다.
	if sessionID != "" {
		_, _ = b.TouchAgentSessionContext(ctx, sessionID)
	}
	started := time.Now()
	for {
		in, err := b.waitScan(ctx, sessionID, agentID, unreadOnly, markRead, limit)
		if err != nil {
			return Inbox{}, err
		}
		if len(in.Messages) > 0 || timeout == 0 || time.Since(started) >= timeout {
			return in, nil
		}
		delay := waitPollInterval
		if remaining := timeout - time.Since(started); remaining < delay {
			delay = remaining
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return Inbox{}, ctx.Err()
		case <-timer.C:
		}
		if sessionID != "" {
			_, _ = b.TouchAgentSessionContext(ctx, sessionID)
		}
	}
}

// waitScan 은 WaitMessages 의 한 주기다. ReceiveInbox 와 같은 잠금·정렬 규칙을 쓴다.
func (b *Board) waitScan(ctx context.Context, sessionID, agentID string, unreadOnly, markRead bool, limit int) (Inbox, error) {
	in := Inbox{Messages: []Message{}}
	err := b.withLock(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		st, err := b.load()
		if err != nil {
			return err
		}
		var idx []int
		for i := range st.Messages {
			m := &st.Messages[i]
			if unreadOnly && m.ReadAt > 0 {
				continue
			}
			if !waitMatches(*m, sessionID, agentID) {
				continue
			}
			idx = append(idx, i)
		}
		in.Total = len(idx)
		if limit > 0 && len(idx) > limit {
			in.Truncated = true
			idx = idx[len(idx)-limit:]
		}
		now := nowSeconds()
		changed := false
		for _, i := range idx {
			m := &st.Messages[i]
			if markRead && m.ReadAt == 0 {
				m.ReadAt = now
				changed = true
			}
			in.Messages = append(in.Messages, *m)
		}
		if changed {
			return b.save(st)
		}
		return nil
	})
	return in, err
}

// waitMatches 는 메시지가 대기 대상에 맞는지 본다.
// 세션 지정 메시지(ToSession)가 있으면 세션 ID로만 비교하고, 없으면 에이전트로 비교한다(옛 메시지 호환).
func waitMatches(m Message, sessionID, agentID string) bool {
	if sessionID != "" && m.ToSession != "" {
		return m.ToSession == sessionID
	}
	if agentID == "" {
		// sessionID 만 준 경우: 세션 지정 메시지는 위에서 걸렀으니 에이전트로 볼 수 없다.
		return false
	}
	return m.ToAgent == agentID
}
