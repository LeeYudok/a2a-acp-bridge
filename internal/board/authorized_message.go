package board

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ErrMessageTaskForbidden makes a missing or inaccessible linked task indistinguishable.
var ErrMessageTaskForbidden = errors.New("linked task not authorized")

// SendParticipantMessage records a message from an authenticated agent. The
// sender's participation in an existing task or reply thread is checked under the write lock.
// Linked messages do not revert a task's terminal lifecycle state.
func (b *Board) SendParticipantMessage(ctx context.Context, from, to, content, intent, taskID, replyTo string) (Message, error) {
	if err := ctx.Err(); err != nil {
		return Message{}, err
	}
	mode := MessageContract()
	messageID := requestedMessageID(ctx)
	var message Message
	err := b.withLock(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		st, err := b.load()
		if err != nil {
			return err
		}
		if messageID != "" {
			if prev, ok := findMessage(st.Messages, messageID); ok {
				message = prev
				return nil
			}
		}
		resolvedTo, resolvedTask, resolvedIntent, err := authorizeMessageTarget(&st, from, to, intent, taskID, replyTo)
		if err != nil {
			return err
		}
		state := ""
		if resolvedTask == "" {
			state = "submitted"
			if resolvedIntent == "reply" {
				state = "working"
			}
		}
		message, err = addMessageReply(&st, from, resolvedTo, content, resolvedIntent, resolvedTask, state, "", replyTo, "", mode)
		if err != nil {
			return err
		}
		if mode == ContractEnforce && len(message.ContractMissing) > 0 {
			return fmt.Errorf("%s: %w: %s", message.Intent, ErrContractMissing, strings.Join(message.ContractMissing, ", "))
		}
		if messageID != "" {
			message.MessageID = messageID
			st.Messages[len(st.Messages)-1] = message
		}
		if len(message.ContractMissing) > 0 && mode == ContractWarn {
			message.Warnings = []string{"contract: missing " + strings.Join(message.ContractMissing, ", ")}
		}
		return b.saveContext(ctx, st)
	})
	return message, err
}

func authorizeMessageTarget(st *boardState, from, to, intent, taskID, replyTo string) (string, string, string, error) {
	if replyTo != "" {
		original, ok := findMessage(st.Messages, replyTo)
		if !ok || original.FromAgent == from || original.ToAgent != from || (to != "" && to != original.FromAgent) {
			return "", "", "", ErrMessageTaskForbidden
		}
		if taskID != "" && taskID != original.TaskID {
			return "", "", "", ErrMessageTaskForbidden
		}
		to = original.FromAgent
		taskID = original.TaskID
		if intent == "" {
			intent = "reply"
		}
	}
	if intent == "" {
		intent = "delegate"
	}
	if taskID != "" {
		i := findTask(st.Tasks, taskID)
		if i == -1 || (st.Tasks[i].Creator != from && st.Tasks[i].Assignee != from) {
			return "", "", "", ErrMessageTaskForbidden
		}
	}
	return to, taskID, intent, nil
}

// UpdateParticipantTaskState updates state only when actor participates in taskID.
// Missing and unauthorized tasks both return ErrMessageTaskForbidden.
func (b *Board) UpdateParticipantTaskState(ctx context.Context, actor, taskID, state string) (Task, error) {
	if err := ctx.Err(); err != nil {
		return Task{}, err
	}
	var out Task
	err := b.withLock(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		st, err := b.load()
		if err != nil {
			return err
		}
		i := findTask(st.Tasks, taskID)
		if i == -1 || (st.Tasks[i].Creator != actor && st.Tasks[i].Assignee != actor) {
			return ErrMessageTaskForbidden
		}
		updated, err := upsertTaskInState(&st, st.Tasks[i].Creator, st.Tasks[i].Assignee, st.Tasks[i].Title, state, taskID, "", nowSeconds())
		if err != nil {
			return err
		}
		if err := b.saveContext(ctx, st); err != nil {
			return err
		}
		out = updated
		return nil
	})
	return out, err
}

// HasSessionAccess reports whether actor participates in a task associated with target
// (a named session or session ID). Unknown targets return false.
func (b *Board) HasSessionAccess(actor, target string) (bool, error) {
	if actor == "" || target == "" {
		return false, nil
	}
	var allowed bool
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		ids := []string{target}
		for _, s := range st.Sessions {
			if s.Name == target || s.SessionID == target {
				if s.SessionID != "" && !slices.Contains(ids, s.SessionID) {
					ids = append(ids, s.SessionID)
				}
			}
		}
		for _, t := range st.Tasks {
			if !slices.Contains(ids, t.SessionRef) {
				continue
			}
			if t.Creator == actor || t.Assignee == actor {
				allowed = true
				return nil
			}
		}
		return nil
	})
	return allowed, err
}

// SessionOwnedByOther reports whether target already belongs to a session or task
// in which actor is not a participant.
func (b *Board) SessionOwnedByOther(actor, target string) (bool, error) {
	if target == "" {
		return false, nil
	}
	var ownedByOther bool
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		ids := []string{target}
		matchedSession := false
		for _, s := range st.Sessions {
			if s.Name == target || s.SessionID == target {
				matchedSession = true
				if s.SessionID != "" && !slices.Contains(ids, s.SessionID) {
					ids = append(ids, s.SessionID)
				}
			}
		}
		seenTask := false
		for _, t := range st.Tasks {
			if !slices.Contains(ids, t.SessionRef) {
				continue
			}
			seenTask = true
			if t.Creator == actor || t.Assignee == actor {
				ownedByOther = false
				return nil
			}
		}
		ownedByOther = seenTask || matchedSession
		return nil
	})
	return ownedByOther, err
}
