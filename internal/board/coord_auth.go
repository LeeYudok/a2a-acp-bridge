package board

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// DefaultHandoffAcceptTTL limits how long a proposed handoff waits for target acceptance.
const DefaultHandoffAcceptTTL = 5 * time.Minute

var (
	// ErrCoordForbidden reports that the caller lacks authority for a coordinator mutation.
	ErrCoordForbidden = errors.New("지휘권 변경 권한이 없음")
	// ErrNoPendingHandoff reports that no handoff proposal is waiting for acceptance.
	ErrNoPendingHandoff = errors.New("수락할 대기 중 지휘권 인계가 없음")
	// ErrHandoffExpired reports that a pending handoff proposal has expired.
	ErrHandoffExpired = errors.New("지휘권 인계 제안이 만료됨")
	// ErrNotHandoffTarget reports that a caller other than the proposed target tried to accept.
	ErrNotHandoffTarget = errors.New("지휘권 인계 대상 에이전트가 아님")
	// ErrIneligibleCandidate reports that no approved eligible successor matches #105 rules.
	ErrIneligibleCandidate = errors.New("지휘권 승계·인계 자격을 충족하지 않음")
)

// AssignCoordinator directly assigns leadership as the operator ("user"), ending any active lease(#105·#107).
func (b *Board) AssignCoordinator(actor, toAgent string, ttl time.Duration, reason string) (CoordinatorLease, error) {
	if actor != OperatorAgent {
		return CoordinatorLease{}, fmt.Errorf("actor=%s: %w", actor, ErrCoordForbidden)
	}
	if !isValidSlug(toAgent) || toAgent == OperatorAgent {
		return CoordinatorLease{}, fmt.Errorf("%q: %w", toAgent, ErrInvalidAgentID)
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
		next := nextAssignedLease(cur, toAgent, actor, reason, ttl, now)
		if err := b.saveCoordFile(&next); err != nil {
			return err
		}
		out = *cloneCoordinator(&next)
		return nil
	})
	return out, err
}

// ProposeHandoff records a pending handoff from the active coordinator to toAgent.
// Leadership and term do not change until toAgent accepts at the same term(#107).
func (b *Board) ProposeHandoff(fromAgent, toAgent string, expectedTerm uint64, reason string, ttl, acceptTTL time.Duration) (CoordinatorLease, error) {
	if !isValidSlug(fromAgent) || fromAgent == OperatorAgent {
		return CoordinatorLease{}, fmt.Errorf("%q: %w", fromAgent, ErrInvalidAgentID)
	}
	if !isValidSlug(toAgent) || toAgent == OperatorAgent || toAgent == fromAgent {
		return CoordinatorLease{}, fmt.Errorf("%q: %w", toAgent, ErrInvalidAgentID)
	}
	if ttl <= 0 {
		ttl = DefaultLeaseTTL
	}
	if acceptTTL <= 0 {
		acceptTTL = DefaultHandoffAcceptTTL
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
		if err := validateLeaderCAS(cur, fromAgent, expectedTerm, now); err != nil {
			return err
		}
		cur.PendingHandoff = &PendingHandoff{
			FromAgent:  fromAgent,
			ToAgent:    toAgent,
			Term:       cur.Term,
			Reason:     strings.TrimSpace(reason),
			TTLSeconds: int64(ttl / time.Second),
			ProposedAt: now,
			ExpiresAt:  now + acceptTTL.Seconds(),
		}
		cur.UpdatedAt = now
		if err := b.saveCoordFile(cur); err != nil {
			return err
		}
		out = *cloneCoordinator(cur)
		return nil
	})
	return out, err
}

// AcceptHandoff commits a pending handoff once when the authenticated target accepts at expectedTerm.
// Stale terms and duplicate accepts are rejected atomically under coord.json flock(#107).
func (b *Board) AcceptHandoff(toAgent string, expectedTerm uint64) (CoordinatorLease, error) {
	if !isValidSlug(toAgent) || toAgent == OperatorAgent {
		return CoordinatorLease{}, fmt.Errorf("%q: %w", toAgent, ErrInvalidAgentID)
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
		if err := validatePendingHandoff(cur, toAgent, expectedTerm, now); err != nil {
			return err
		}
		ttl := DefaultLeaseTTL
		if cur.PendingHandoff.TTLSeconds > 0 {
			ttl = time.Duration(cur.PendingHandoff.TTLSeconds) * time.Second
		}
		next := nextAssignedLease(cur, toAgent, cur.PendingHandoff.FromAgent, cur.PendingHandoff.Reason, ttl, now)
		if err := b.saveCoordFile(&next); err != nil {
			return err
		}
		out = *cloneCoordinator(&next)
		return nil
	})
	return out, err
}

func validatePendingHandoff(cur *CoordinatorLease, toAgent string, expectedTerm uint64, now float64) error {
	if cur == nil {
		return ErrNoPendingHandoff
	}
	if cur.Term != expectedTerm {
		return fmt.Errorf("현재=%d, 요청=%d: %w", cur.Term, expectedTerm, ErrTermMismatch)
	}
	p := cur.PendingHandoff
	if p == nil {
		return ErrNoPendingHandoff
	}
	if p.Term != expectedTerm {
		return fmt.Errorf("인계=%d, 요청=%d: %w", p.Term, expectedTerm, ErrTermMismatch)
	}
	if p.ToAgent != toAgent {
		return fmt.Errorf("대상=%s, 요청=%s: %w", p.ToAgent, toAgent, ErrNotHandoffTarget)
	}
	if now >= p.ExpiresAt {
		return ErrHandoffExpired
	}
	if cur.HandedOffTo != "" {
		return ErrLeaseHandedOff
	}
	if now >= cur.LeaseUntil {
		return ErrLeaseExpired
	}
	return nil
}

func nextAssignedLease(cur *CoordinatorLease, leader, assignedBy, reason string, ttl time.Duration, now float64) CoordinatorLease {
	var curTerm uint64
	var prevLeader, deputy, deputyBy string
	var deputyAt float64
	var active, order []string
	if cur != nil {
		curTerm = cur.Term
		prevLeader = cur.Leader
		deputy = cur.Deputy
		deputyBy = cur.DeputyAssignedBy
		deputyAt = cur.DeputyUpdatedAt
		active = cur.ActiveAgents
		order = slices.Clone(cur.SuccessionOrder)
	}
	return CoordinatorLease{
		Leader:           leader,
		Term:             curTerm + 1,
		LeaseUntil:       now + ttl.Seconds(),
		UpdatedAt:        now,
		PreviousLeader:   prevLeader,
		Reason:           strings.TrimSpace(reason),
		ActiveAgents:     cleanAgents(active, leader),
		AssignedBy:       assignedBy,
		Deputy:           deputy,
		DeputyAssignedBy: deputyBy,
		DeputyUpdatedAt:  deputyAt,
		SuccessionOrder:  order,
	}
}
