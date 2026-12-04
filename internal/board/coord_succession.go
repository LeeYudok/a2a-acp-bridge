package board

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// SetDeputy records or clears the designated deputy coordinator.
// Only the operator ("user") or the active coordinator at expectedTerm may change it(#107).
func (b *Board) SetDeputy(actor, deputy string, expectedTerm uint64) (CoordinatorLease, error) {
	if deputy != "" && (!isValidSlug(deputy) || deputy == OperatorAgent) {
		return CoordinatorLease{}, fmt.Errorf("%q: %w", deputy, ErrInvalidAgentID)
	}
	if err := b.ensureCoordMigrated(); err != nil {
		return CoordinatorLease{}, err
	}
	var out CoordinatorLease
	err := b.withCoordLock(func() error {
		cur, _, err := b.loadCoordFile()
		if err != nil {
			return err
		}
		now := nowSeconds()
		if actor != OperatorAgent {
			if err := validateLeaderCAS(cur, actor, expectedTerm, now); err != nil {
				return err
			}
		} else if cur == nil {
			cur = &CoordinatorLease{}
		}
		cur.Deputy = deputy
		cur.DeputyAssignedBy = actor
		cur.DeputyUpdatedAt = now
		cur.UpdatedAt = now
		if err := b.saveCoordState(coordState{Coordinator: cur}); err != nil {
			return err
		}
		out = *cloneCoordinator(cur)
		return nil
	})
	return out, err
}

// SetSuccessionOrder records the operator-approved priority succession list(#105·#107).
func (b *Board) SetSuccessionOrder(actor string, order []string) (CoordinatorLease, error) {
	if actor != OperatorAgent {
		return CoordinatorLease{}, fmt.Errorf("actor=%s: %w", actor, ErrCoordForbidden)
	}
	cleaned := make([]string, 0, len(order))
	for _, id := range order {
		id = strings.TrimSpace(id)
		if !isValidSlug(id) || id == OperatorAgent {
			return CoordinatorLease{}, fmt.Errorf("%q: %w", id, ErrInvalidAgentID)
		}
		if !slices.Contains(cleaned, id) {
			cleaned = append(cleaned, id)
		}
	}
	if err := b.ensureCoordMigrated(); err != nil {
		return CoordinatorLease{}, err
	}
	var out CoordinatorLease
	err := b.withCoordLock(func() error {
		cur, _, err := b.loadCoordFile()
		if err != nil {
			return err
		}
		if cur == nil {
			cur = &CoordinatorLease{}
		}
		cur.SuccessionOrder = cleaned
		cur.UpdatedAt = nowSeconds()
		if err := b.saveCoordState(coordState{Coordinator: cur}); err != nil {
			return err
		}
		out = *cloneCoordinator(cur)
		return nil
	})
	return out, err
}

// SucceedCoordinator transfers an expired or vacant lease to the first eligible candidate
// following #105 priority: designated deputy first, then operator-approved succession order.
func (b *Board) SucceedCoordinator(agentID string, expectedTerm uint64, ttl time.Duration, reason string, eligible func(string) bool) (CoordinatorLease, error) {
	if !isValidSlug(agentID) || agentID == OperatorAgent {
		return CoordinatorLease{}, fmt.Errorf("%q: %w", agentID, ErrInvalidAgentID)
	}
	if ttl <= 0 {
		ttl = DefaultLeaseTTL
	}
	if err := b.ensureCoordMigrated(); err != nil {
		return CoordinatorLease{}, err
	}
	var out CoordinatorLease
	err := b.withCoordLock(func() error {
		cur, _, err := b.loadCoordFile()
		if err != nil {
			return err
		}
		now := nowSeconds()
		if err := validateSuccession(cur, agentID, expectedTerm, now, eligible); err != nil {
			return err
		}
		next := nextAssignedLease(cur, agentID, "succession", reason, ttl, now)
		if err := b.saveCoordState(coordState{Coordinator: &next}); err != nil {
			return err
		}
		out = *cloneCoordinator(&next)
		return nil
	})
	return out, err
}

func validateSuccession(cur *CoordinatorLease, agentID string, expectedTerm uint64, now float64, eligible func(string) bool) error {
	if cur != nil && cur.Leader != "" && cur.HandedOffTo == "" && now < cur.LeaseUntil {
		return fmt.Errorf("leader=%s, term=%d: %w", cur.Leader, cur.Term, ErrLeaseActive)
	}
	var curTerm uint64
	if cur != nil {
		curTerm = cur.Term
	}
	if curTerm != expectedTerm {
		return fmt.Errorf("현재=%d, 요청=%d: %w", curTerm, expectedTerm, ErrTermMismatch)
	}
	winner := firstEligibleSuccessor(cur, eligible)
	if winner == "" {
		return ErrIneligibleCandidate
	}
	if winner != agentID {
		return fmt.Errorf("우선 승계 후보=%s, 요청=%s: %w", winner, agentID, ErrCoordForbidden)
	}
	return nil
}

func firstEligibleSuccessor(cur *CoordinatorLease, eligible func(string) bool) string {
	if cur == nil || eligible == nil {
		return ""
	}
	if cur.Deputy != "" && eligible(cur.Deputy) {
		return cur.Deputy
	}
	for _, id := range cur.SuccessionOrder {
		if id != "" && id != cur.Deputy && eligible(id) {
			return id
		}
	}
	return ""
}
