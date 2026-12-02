package board

import (
	"context"
	"fmt"
)

// SendReply 는 replyTo 메시지의 task_id 를 이어 받아 답을 기록한다(#95 보강: reply 스레드).
// replyTo 가 비면 SendMessage 와 같다. 원 메시지가 없으면 ErrMessageNotFound 다.
func (b *Board) SendReply(fromAgent, toAgent, content, intent, replyTo string) (Message, error) {
	return b.SendReplyContext(context.Background(), fromAgent, toAgent, content, intent, replyTo)
}

// SendReplyContext checks cancellation before committing and reuses an existing request ID.
func (b *Board) SendReplyContext(ctx context.Context, fromAgent, toAgent, content, intent, replyTo string) (Message, error) {
	if intent == "" {
		intent = "reply"
	}
	messageID := requestedMessageID(ctx)
	var msg Message
	err := b.withLock(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		st, err := b.load()
		if err != nil {
			return err
		}
		if messageID != "" {
			if previous, ok := findMessage(st.Messages, messageID); ok {
				msg = previous
				return nil
			}
		}
		orig, ok := findMessage(st.Messages, replyTo)
		if !ok {
			return fmt.Errorf("reply_to %s: %w", replyTo, ErrMessageNotFound)
		}
		if toAgent == "" {
			toAgent = orig.FromAgent
		}
		state := "submitted"
		if intent == "reply" {
			state = "working"
		}
		msg, err = addMessageReply(&st, fromAgent, toAgent, content, intent, orig.TaskID, state, "", replyTo)
		if err != nil {
			return err
		}
		if messageID != "" {
			msg.MessageID = messageID
			st.Messages[len(st.Messages)-1] = msg
		}
		return b.saveContext(ctx, st)
	})
	return msg, err
}
