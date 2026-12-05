package board

import (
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
