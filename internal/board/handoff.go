package board

import (
	"context"
	"fmt"
)

// PostSyncMessage records a sync notification on an existing task without altering its state.
func (b *Board) PostSyncMessage(fromAgent, toAgent, content, taskID string) (Message, error) {
	return b.recordMessage(context.Background(), fromAgent, toAgent, content, "sync", taskID, "", "")
}

// BeginJobHandoff starts or idempotently reuses an active preemptive handoff for taskID.
// When an active handoff for the same FromAgent already exists, existing is returned with reused=true.
func (b *Board) BeginJobHandoff(taskID, runner string, rec HandoffRecord) (HandoffRecord, bool, error) {
	var out HandoffRecord
	var reused bool
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		t, err := openJobTask(&st, taskID, runner)
		if err != nil {
			return err
		}
		if cur := t.Job.Handoff; cur != nil {
			if cur.FromAgent == rec.FromAgent && isActiveHandoffStatus(cur.Status) {
				out, reused = cloneHandoff(*cur), true
				return nil
			}
			if cur.FromAgent == rec.FromAgent && cur.Status == HandoffCompleted {
				out, reused = cloneHandoff(*cur), true
				return fmt.Errorf("%s: %w", taskID, ErrHandoffDuplicate)
			}
			if cur.Status == HandoffCompleted {
				t.Job.HandoffHistory = append(t.Job.HandoffHistory, cloneHandoff(*cur))
			}
		}
		if rec.FromAgent != "" && t.Job.Agent != "" && t.Job.Agent != rec.FromAgent {
			return fmt.Errorf("%s (owner=%s, requested=%s): %w", taskID, t.Job.Agent, rec.FromAgent, ErrHandoffDuplicate)
		}
		if rec.ID == "" {
			if rec.ID, err = newID("ho"); err != nil {
				return err
			}
		}
		now := nowSeconds()
		rec.TaskID, rec.Status, rec.CreatedAt, rec.UpdatedAt = taskID, HandoffPreparing, now, now
		cp := cloneHandoff(rec)
		t.Job.Phase = JobHandingOff
		t.Job.Handoff = &cp
		if cp.Usage != nil {
			t.Job.Usage = cloneUsage(cp.Usage)
		}
		t.UpdatedAt = now
		out = cloneHandoff(cp)
		return b.save(st)
	})
	return out, reused, err
}

// UpdateJobHandoff mutates the active handoff record matching handoffID under the board lock.
func (b *Board) UpdateJobHandoff(taskID, runner, handoffID string, fn func(*Task, *HandoffRecord) error) (HandoffRecord, error) {
	var out HandoffRecord
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		t, err := openJobTask(&st, taskID, runner)
		if err != nil {
			return err
		}
		h, err := requireHandoff(t, handoffID)
		if err != nil {
			return err
		}
		if fn != nil {
			if err := fn(t, h); err != nil {
				return err
			}
		}
		now := nowSeconds()
		h.UpdatedAt, t.UpdatedAt = now, now
		out = cloneHandoff(*h)
		return b.save(st)
	})
	return out, err
}

// RecordHandoffOffer transitions a preparing handoff to offered for one candidate.
func (b *Board) RecordHandoffOffer(taskID, handoffID, candidate, msgID string) (HandoffRecord, error) {
	return b.UpdateJobHandoff(taskID, "", handoffID, func(_ *Task, h *HandoffRecord) error {
		if h.Status == HandoffCompleted || h.Status == HandoffNoCandidate {
			return fmt.Errorf("%s: %w", handoffID, ErrHandoffClosed)
		}
		if h.Status != HandoffPreparing {
			return fmt.Errorf("%s (status=%s): %w", handoffID, h.Status, ErrHandoffStale)
		}
		h.Status = HandoffOffered
		h.OfferedTo = candidate
		h.Attempts = append(h.Attempts, HandoffAttempt{
			Candidate: candidate, MessageID: msgID, Delivered: true, At: nowSeconds(),
		})
		return nil
	})
}

// RespondJobHandoff records a candidate's acceptance or decline, rejecting stale or late confirmations.
func (b *Board) RespondJobHandoff(taskID, handoffID, candidate string, accept bool, reason string) (HandoffRecord, error) {
	return b.UpdateJobHandoff(taskID, "", handoffID, func(_ *Task, h *HandoffRecord) error {
		if h.Status == HandoffCompleted || h.Status == HandoffNoCandidate {
			return fmt.Errorf("%s: %w", handoffID, ErrHandoffClosed)
		}
		if h.Status != HandoffOffered || h.OfferedTo != candidate {
			return fmt.Errorf("%s (status=%s, offered_to=%s, responder=%s): %w", handoffID, h.Status, h.OfferedTo, candidate, ErrHandoffStale)
		}
		now := nowSeconds()
		updated := false
		for i := len(h.Attempts) - 1; i >= 0; i-- {
			if h.Attempts[i].Candidate == candidate {
				h.Attempts[i].Accepted, h.Attempts[i].Reason, h.Attempts[i].At = accept, reason, now
				updated = true
				break
			}
		}
		if !updated {
			h.Attempts = append(h.Attempts, HandoffAttempt{
				Candidate: candidate, Delivered: true, Accepted: accept, Reason: reason, At: now,
			})
		}
		h.OfferedTo = ""
		if accept {
			h.Status, h.ToAgent = HandoffAccepted, candidate
		} else {
			h.Status = HandoffPreparing
		}
		return nil
	})
}

// CompleteJobHandoff marks an accepted handoff as completed and applies ownership changes atomically.
func (b *Board) CompleteJobHandoff(taskID, runner, handoffID string, mut func(*Task, *HandoffRecord)) (Task, error) {
	var out Task
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		t, err := openJobTask(&st, taskID, runner)
		if err != nil {
			return err
		}
		h, err := requireHandoff(t, handoffID)
		if err != nil {
			return err
		}
		if h.Status == HandoffCompleted {
			return fmt.Errorf("%s: %w", handoffID, ErrHandoffClosed)
		}
		if h.Status != HandoffAccepted {
			return fmt.Errorf("%s (status=%s): %w", handoffID, h.Status, ErrHandoffStale)
		}
		now := nowSeconds()
		h.Status, h.UpdatedAt = HandoffCompleted, now
		if mut != nil {
			mut(t, h)
		}
		t.UpdatedAt = now
		out = attachMessages(*t, st.Messages)
		return b.save(st)
	})
	return out, err
}

// FailJobHandoffNoCandidate preserves the handoff record when no eligible candidate accepted.
func (b *Board) FailJobHandoffNoCandidate(taskID, runner, handoffID, reason string) (Task, error) {
	var out Task
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		t, err := openJobTask(&st, taskID, runner)
		if err != nil {
			return err
		}
		h, err := requireHandoff(t, handoffID)
		if err != nil {
			return err
		}
		now := nowSeconds()
		h.Status, h.OfferedTo, h.UpdatedAt = HandoffNoCandidate, "", now
		t.State, t.Job.Phase, t.Job.LastError = "input-required", JobInterrupted, reason
		t.UpdatedAt = now
		out = attachMessages(*t, st.Messages)
		return b.save(st)
	})
	return out, err
}

func openJobTask(st *boardState, taskID, runner string) (*Task, error) {
	i := findTask(st.Tasks, taskID)
	if i < 0 {
		return nil, fmt.Errorf("%s: %w", taskID, ErrTaskNotFound)
	}
	t := &st.Tasks[i]
	if runner != "" {
		return t, ownedOpen(t, runner)
	}
	if t.Job == nil {
		return nil, fmt.Errorf("%s: %w", taskID, ErrNoJob)
	}
	if terminalState(t.State) {
		return nil, fmt.Errorf("%s: %w (%s)", taskID, ErrJobClosed, t.State)
	}
	return t, nil
}

func requireHandoff(t *Task, handoffID string) (*HandoffRecord, error) {
	if t.Job == nil || t.Job.Handoff == nil {
		return nil, fmt.Errorf("%s: %w", t.TaskID, ErrNoHandoff)
	}
	if handoffID != "" && t.Job.Handoff.ID != handoffID {
		return nil, fmt.Errorf("%s (current=%s, requested=%s): %w", t.TaskID, t.Job.Handoff.ID, handoffID, ErrHandoffStale)
	}
	return t.Job.Handoff, nil
}
