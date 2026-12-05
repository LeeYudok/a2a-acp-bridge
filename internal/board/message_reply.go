package board

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ErrReplyNotAddressed 는 나에게 온 메시지가 아닌 것에 reply_to 로 답을 이으려 할 때 반환한다(#118)
var ErrReplyNotAddressed = errors.New("reply_to 는 나에게 온 메시지에만 이을 수 있음")

// OperatorAgent 는 사람 운영자다. 운영자는 보드의 어느 메시지에도 답을 이을 수 있다(받는 사람은 원 발신자로 고정).
const OperatorAgent = "user"

// checkReplyDirection 은 reply_to 답의 방향을 검사하고 받는 사람을 정한다(#118).
// 답하는 사람은 원 메시지의 수신자여야 하고(운영자 user 는 예외), 받는 사람은 원 발신자다.
// 자기 메시지에 답을 잇는 것은 운영자도 허용하지 않는다.
func checkReplyDirection(orig Message, from, to string, operator bool) (string, error) {
	switch {
	case orig.FromAgent == from:
		return "", fmt.Errorf("reply_to %s: 자기 메시지에는 답을 이을 수 없음: %w", orig.MessageID, ErrReplyNotAddressed)
	case orig.ToAgent != from && !operator:
		return "", fmt.Errorf("reply_to %s 의 수신자는 %s 인데 %s 가 답함: %w", orig.MessageID, orig.ToAgent, from, ErrReplyNotAddressed)
	case to != "" && to != orig.FromAgent:
		return "", fmt.Errorf("reply_to %s 의 답은 원 발신자 %s 에게만 보낼 수 있음(받는 사람 %s): %w", orig.MessageID, orig.FromAgent, to, ErrReplyNotAddressed)
	}
	return orig.FromAgent, nil
}

// SendContractMessage validates and records the message in one board transaction.
func (b *Board) SendContractMessage(ctx context.Context, msg Message, operator bool) (Message, error) {
	if err := ctx.Err(); err != nil {
		return Message{}, err
	}
	mode := MessageContract()
	messageID := requestedMessageID(ctx)
	err := b.withLock(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		st, err := b.load()
		if err != nil {
			return err
		}
		if previous, ok := findMessage(st.Messages, messageID); ok {
			msg = previous
			return nil
		}
		if msg.ReplyTo != "" {
			if err := resolveReply(st.Messages, &msg, operator); err != nil {
				return err
			}
		}
		state := "submitted"
		if msg.Intent == "reply" {
			state = replyTaskState(st.Messages, msg.ReplyTo)
		}
		msg, err = addMessageReply(&st, msg.FromAgent, msg.ToAgent, msg.Content, msg.Intent, msg.TaskID, state, "", msg.ReplyTo, msg.ToSession, mode)
		if err != nil {
			return err
		}
		if mode == ContractEnforce && len(msg.ContractMissing) > 0 {
			return fmt.Errorf("%s: %w: %s — `dok3orchestrator msg-template` 로 틀을 받으세요", msg.Intent, ErrContractMissing, strings.Join(msg.ContractMissing, ", "))
		}
		if messageID != "" {
			msg.MessageID = messageID
			st.Messages[len(st.Messages)-1] = msg
		}
		return b.saveContext(ctx, st)
	})
	return msg, err
}

func resolveReply(messages []Message, msg *Message, operator bool) error {
	orig, ok := findMessage(messages, msg.ReplyTo)
	if !ok {
		return fmt.Errorf("reply_to %s: %w", msg.ReplyTo, ErrMessageNotFound)
	}
	if msg.TaskID != "" && msg.TaskID != orig.TaskID {
		return fmt.Errorf("task_id %s 와 reply_to %s 의 task_id %s 가 다릅니다", msg.TaskID, msg.ReplyTo, orig.TaskID)
	}
	to, err := checkReplyDirection(orig, msg.FromAgent, msg.ToAgent, operator)
	if err != nil {
		return err
	}
	msg.ToAgent, msg.TaskID = to, orig.TaskID
	return nil
}

// SendReply 는 replyTo 메시지의 task_id 를 이어 받아 답을 기록한다(#95 보강: reply 스레드).
// 원 메시지가 없으면 ErrMessageNotFound, 방향이 맞지 않으면 ErrReplyNotAddressed 다(#118).
func (b *Board) SendReply(fromAgent, toAgent, content, intent, replyTo string) (Message, error) {
	return b.SendReplyContext(context.Background(), fromAgent, toAgent, content, intent, replyTo)
}

// SendReplyContext checks cancellation before committing and reuses an existing request ID.
func (b *Board) SendReplyContext(ctx context.Context, fromAgent, toAgent, content, intent, replyTo string) (Message, error) {
	if err := ctx.Err(); err != nil {
		return Message{}, err
	}
	if intent == "" {
		intent = "reply"
	}
	messageID := requestedMessageID(ctx)
	msg := Message{FromAgent: fromAgent, ToAgent: toAgent, Content: content, Intent: intent, ReplyTo: replyTo}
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
		if err := resolveReply(st.Messages, &msg, fromAgent == OperatorAgent); err != nil {
			return err
		}
		state := "submitted"
		if intent == "reply" {
			state = replyTaskState(st.Messages, msg.ReplyTo)
		}
		msg, err = addMessageReply(&st, msg.FromAgent, msg.ToAgent, msg.Content, msg.Intent, msg.TaskID, state, "", msg.ReplyTo, "", MessageContract())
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

// LookupMessage 는 message_id 로 메시지를 찾는다
func (b *Board) LookupMessage(id string) (Message, error) {
	var out Message
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		m, ok := findMessage(st.Messages, id)
		if !ok {
			return fmt.Errorf("%s: %w", id, ErrMessageNotFound)
		}
		out = m
		return nil
	})
	return out, err
}

func findMessage(msgs []Message, id string) (Message, bool) {
	if strings.TrimSpace(id) == "" {
		return Message{}, false
	}
	for _, m := range msgs {
		if m.MessageID == id {
			return m, true
		}
	}
	return Message{}, false
}

// replyTaskState 는 reply 메시지가 이어 붙는 원 메시지의 의도에 따라 태스크 상태를 정한다.
// 점호(rollcall)·일 요청(request_work) 스레드는 답장이 오면 completed 로 닫아 실제 작업(working) 수에 섞이지 않게 한다(#112).
func replyTaskState(msgs []Message, replyTo string) string {
	if orig, ok := findMessage(msgs, replyTo); ok {
		if orig.Intent == IntentRollcall || orig.Intent == IntentRequestWork {
			return "completed"
		}
	}
	return "working"
}
