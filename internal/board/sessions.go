package board

import (
	"fmt"
	"slices"
)

// Inbox 는 수신함 조회 결과다. Total 은 조건에 맞는 전체 건수, Truncated 는 limit 때문에 일부만 돌려줬는지다.
type Inbox struct {
	Messages  []Message
	Total     int
	Truncated bool
}

// ReceiveMessages 는 대상 에이전트의 수신 메시지를 조회하고 필요 시 읽음 처리한다.
// limit 를 넘으면 가장 최근 limit 건을 돌려준다(#90). 결과는 오래된 순이다.
func (b *Board) ReceiveMessages(agentID string, unreadOnly, markRead bool, limit int) ([]Message, error) {
	in, err := b.ReceiveInbox(agentID, unreadOnly, markRead, limit, false)
	return in.Messages, err
}

// ReceiveInbox 는 조건에 맞는 메시지 중 limit 건을 고른다. oldestFirst 가 false 면 가장 최근 것을,
// true 면 가장 오래된 것을 고른다. 결과는 어느 쪽이든 오래된 순으로 정렬하고, 돌려준 메시지만 읽음 처리한다.
// 예전에는 오래된 순으로 limit 에서 멈춰, 오래된 미읽음이 쌓이면 새 메시지가 결과에 들어오지 못했다(#90).
func (b *Board) ReceiveInbox(agentID string, unreadOnly, markRead bool, limit int, oldestFirst bool) (Inbox, error) {
	return b.ReceiveInboxForSession(agentID, "", unreadOnly, markRead, limit, oldestFirst)
}

// ReceiveInboxForSession 은 자기 세션 앞(to_session) 메시지와 종류 전체 앞 메시지를 함께 조회한다(#89).
// sessionID 가 비어 있으면 기존 ReceiveInbox 와 동일하게 agentID 기준으로만 조회한다.
func (b *Board) ReceiveInboxForSession(agentID, sessionID string, unreadOnly, markRead bool, limit int, oldestFirst bool) (Inbox, error) {
	in := Inbox{Messages: []Message{}}
	err := b.withLock(func() error {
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
			if oldestFirst {
				idx = idx[:limit]
			} else {
				idx = idx[len(idx)-limit:]
			}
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

// GetTask 는 특정 task_id 의 상세 정보와 메시지 목록을 반환한다
func (b *Board) GetTask(taskID string) (Task, error) {
	var out Task
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		for _, t := range st.Tasks {
			if t.TaskID == taskID {
				out = attachMessages(t, st.Messages)
				return nil
			}
		}
		return fmt.Errorf("%s: %w", taskID, ErrTaskNotFound)
	})
	return out, err
}

// ListTasks 는 최근 수정 순으로 태스크 목록을 반환한다
func (b *Board) ListTasks(limit int) ([]Task, error) {
	var out []Task
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		cloned := slices.Clone(st.Tasks)
		slices.Reverse(cloned)
		if limit > 0 && len(cloned) > limit {
			cloned = cloned[:limit]
		}
		out = cloned
		return nil
	})
	return out, err
}

// UpsertSession 은 이름 기반 세션(acpx -s <name>)을 생성하거나 갱신한다
func (b *Board) UpsertSession(name, agent, sessionID, cwd, mode, model string) (NamedSession, error) {
	var out NamedSession
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		now := nowSeconds()
		for i := range st.Sessions {
			s := &st.Sessions[i]
			if s.Name != name || (agent != "" && s.Agent != agent) {
				continue
			}
			applySessionUpdates(s, sessionID, cwd, mode, model, now)
			if err := b.save(st); err != nil {
				return err
			}
			out = *s
			return nil
		}
		created := NamedSession{
			Name:      name,
			Agent:     agent,
			SessionID: sessionID,
			Cwd:       cwd,
			Mode:      mode,
			Model:     model,
			CreatedAt: now,
			UpdatedAt: now,
		}
		st.Sessions = append(st.Sessions, created)
		if err := b.save(st); err != nil {
			return err
		}
		out = created
		return nil
	})
	return out, err
}

func applySessionUpdates(s *NamedSession, sessionID, cwd, mode, model string, now float64) {
	if sessionID != "" {
		s.SessionID = sessionID
	}
	if cwd != "" {
		s.Cwd = cwd
	}
	if mode != "" {
		s.Mode = mode
	}
	if model != "" {
		s.Model = model
	}
	s.Closed = false
	s.UpdatedAt = now
}

// ResolveSession 은 세션 이름 또는 세션 ID로 저장된 NamedSession 을 찾는다
func (b *Board) ResolveSession(nameOrID, agent string) (NamedSession, error) {
	var out NamedSession
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		for _, s := range st.Sessions {
			if s.Closed {
				continue
			}
			if (s.Name == nameOrID || s.SessionID == nameOrID) && (agent == "" || s.Agent == agent) {
				out = s
				return nil
			}
		}
		return fmt.Errorf("%s: %w", nameOrID, ErrSessionNotFound)
	})
	return out, err
}

// CloseNamedSession 은 이름 또는 세션 ID에 해당하는 세션을 닫힘(closed) 처리한다
func (b *Board) CloseNamedSession(nameOrID string) (NamedSession, error) {
	var out NamedSession
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		now := nowSeconds()
		for i := range st.Sessions {
			s := &st.Sessions[i]
			if s.Name == nameOrID || s.SessionID == nameOrID {
				s.Closed = true
				s.UpdatedAt = now
				if err := b.save(st); err != nil {
					return err
				}
				out = *s
				return nil
			}
		}
		return fmt.Errorf("%s: %w", nameOrID, ErrSessionNotFound)
	})
	return out, err
}

// ListSessions 는 등록된 NamedSession 목록을 반환한다
func (b *Board) ListSessions(includeClosed bool) ([]NamedSession, error) {
	var out []NamedSession
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		out = []NamedSession{}
		for _, s := range st.Sessions {
			if !includeClosed && s.Closed {
				continue
			}
			out = append(out, s)
		}
		return nil
	})
	return out, err
}

func normalizeBoardState(st boardState) boardState {
	if st.Tasks == nil {
		st.Tasks = []Task{}
	}
	if st.Messages == nil {
		st.Messages = []Message{}
	}
	if st.Sessions == nil {
		st.Sessions = []NamedSession{}
	}
	if st.WorkRequests == nil {
		st.WorkRequests = []WorkRequest{}
	}
	if st.Rollcalls == nil {
		st.Rollcalls = []Rollcall{}
	}
	if st.AgentSessions == nil {
		st.AgentSessions = []AgentSession{}
	}
	return st
}

func attachMessages(t Task, all []Message) Task {
	msgs := []Message{}
	for _, m := range all {
		if m.TaskID == t.TaskID {
			msgs = append(msgs, m)
		}
	}
	t.Messages = msgs
	if t.Artifacts == nil {
		t.Artifacts = []Artifact{}
	}
	return t
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
