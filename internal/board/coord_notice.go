package board

import (
	"fmt"
	"strings"
)

// BroadcastSync 는 공지용 sync 메시지를 수신자 목록의 받은편지함에 한 번의 원자 저장으로 남긴다(#103).
// 작업(Task)을 새로 만들지 않아 모니터 에이전트 상태와 최근 태스크 목록을 오염시키지 않는다.
func (b *Board) BroadcastSync(fromAgent string, recipients []string, content string) ([]Message, error) {
	targets := uniqueRecipients(recipients)
	if len(targets) == 0 {
		return []Message{}, nil
	}
	if strings.TrimSpace(fromAgent) == "" {
		fromAgent = OperatorAgent
	}
	var sent []Message
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		now := nowSeconds()
		out := make([]Message, 0, len(targets))
		for _, to := range targets {
			id, err := newID("msg")
			if err != nil {
				return err
			}
			msg := Message{
				MessageID: id,
				FromAgent: fromAgent,
				ToAgent:   to,
				Intent:    "sync",
				Content:   content,
				CreatedAt: now,
			}
			st.Messages = append(st.Messages, msg)
			out = append(out, msg)
		}
		if err := b.save(st); err != nil {
			return err
		}
		sent = out
		return nil
	})
	return sent, err
}

func uniqueRecipients(recipients []string) []string {
	seen := make(map[string]bool, len(recipients))
	out := make([]string, 0, len(recipients))
	for _, r := range recipients {
		trimmed := strings.TrimSpace(r)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out
}

func validateLeaderCAS(cur *CoordinatorLease, agentID string, expectedTerm uint64, now float64) error {
	if cur == nil || cur.Leader != agentID {
		return fmt.Errorf("요청=%s: %w", agentID, ErrNotCoordinator)
	}
	if cur.Term != expectedTerm {
		return fmt.Errorf("현재=%d, 요청=%d: %w", cur.Term, expectedTerm, ErrTermMismatch)
	}
	if cur.HandedOffTo != "" {
		return fmt.Errorf("leader=%s, term=%d: %w", cur.Leader, cur.Term, ErrLeaseHandedOff)
	}
	if now >= cur.LeaseUntil {
		return fmt.Errorf("leader=%s, term=%d: %w", cur.Leader, cur.Term, ErrLeaseExpired)
	}
	return nil
}

func canTakeover(cur *CoordinatorLease, agentID string, expectedTerm uint64, now float64, reason string, force bool) error {
	if cur.Term != expectedTerm {
		return fmt.Errorf("현재=%d, 요청=%d: %w", cur.Term, expectedTerm, ErrTermMismatch)
	}
	if cur.Leader == agentID || cur.HandedOffTo == "*" || cur.HandedOffTo == agentID || now >= cur.LeaseUntil {
		return nil
	}
	if !force {
		return fmt.Errorf("leader=%s, term=%d: %w", cur.Leader, cur.Term, ErrLeaseActive)
	}
	if strings.TrimSpace(reason) == "" {
		return fmt.Errorf("leader=%s, term=%d: %w", cur.Leader, cur.Term, ErrReasonRequired)
	}
	return nil
}

func cleanAgents(agents []string, include string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, a := range agents {
		if isValidSlug(a) && !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	if isValidSlug(include) && !seen[include] {
		out = append(out, include)
	}
	return out
}

func isValidSlug(id string) bool {
	if len(id) == 0 || len(id) > 24 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 && !alnum {
			return false
		}
		if !alnum && c != '-' {
			return false
		}
	}
	return true
}
