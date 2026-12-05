package board

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	// DefaultLeaseTTL 은 오케스트레이터 지휘 리스 기본 유효 시간이다
	DefaultLeaseTTL = 60 * time.Minute
	// DefaultCoordinatorAbsentAfter 는 마지막 heartbeat 이후 지휘자 부재 판정·박탈 기본 시간이다(#105)
	DefaultCoordinatorAbsentAfter = 180 * time.Second
	// DefaultCoordinatorHeartbeat 는 지휘자 heartbeat 권장 주기다(#105)
	DefaultCoordinatorHeartbeat = 60 * time.Second
)

var (
	// ErrTermMismatch 는 expected_term 이 현재 지휘권 임기 번호와 다를 때 반환한다
	ErrTermMismatch = errors.New("지휘권 임기 번호(expected_term) 불일치")
	// ErrLeaseActive 는 활성 리스가 아직 유효해 승계할 수 없을 때 반환한다
	ErrLeaseActive = errors.New("현재 지휘자의 리스가 아직 만료되지 않음")
	// ErrLeaseExpired 는 만료된 리스를 renew·handoff 하려 할 때 반환한다
	ErrLeaseExpired = errors.New("만료된 지휘권 리스는 갱신·이양할 수 없음")
	// ErrLeaseHandedOff 는 개방 이양된 리스를 다시 renew·handoff 하려 할 때 반환한다
	ErrLeaseHandedOff = errors.New("개방 이양 상태의 리스는 갱신·재이양할 수 없음")
	// ErrNotCoordinator 는 현재 지휘자가 아닌 에이전트가 갱신/이양을 시도할 때 반환한다
	ErrNotCoordinator = errors.New("현재 지휘자만 리스를 갱신·이양할 수 있음")
	// ErrReasonRequired 는 사유가 필수인 작업에서 사유가 비어 있으면 반환한다
	ErrReasonRequired = errors.New("사유(reason)가 필요함")
	// ErrInvalidAgentID 는 에이전트 ID가 소문자 slug 규격에 맞지 않을 때 반환한다
	ErrInvalidAgentID = errors.New("에이전트 ID는 ^[a-z0-9][a-z0-9-]{0,23}$ 형식이어야 함")
)

// PendingHandoff 는 현재 지휘자가 제안하고 수신자 수락을 기다리는 2단계 인계 요청이다(#107)
type PendingHandoff struct {
	FromAgent  string  `json:"from_agent"`
	ToAgent    string  `json:"to_agent"`
	Term       uint64  `json:"term"`
	Reason     string  `json:"reason,omitempty"`
	TTLSeconds int64   `json:"ttl_seconds,omitempty"`
	ProposedAt float64 `json:"proposed_at"`
	ExpiresAt  float64 `json:"expires_at"`
}

// CoordinatorLease 는 Split-Brain 없는 단일 오케스트레이터 지휘권 리스다
type CoordinatorLease struct {
	Leader         string   `json:"leader"`
	Term           uint64   `json:"term"`
	LeaseUntil     float64  `json:"lease_until"`
	UpdatedAt      float64  `json:"updated_at"`
	LastHeartbeat  float64  `json:"last_heartbeat,omitempty"`
	PreviousLeader string   `json:"previous_leader,omitempty"`
	AssignedBy     string   `json:"assigned_by,omitempty"`
	Revoked        string   `json:"revoked,omitempty"`
	RevokedAt      float64  `json:"revoked_at,omitempty"`
	Reason         string   `json:"reason,omitempty"`
	ActiveAgents   []string `json:"active_agents,omitempty"`
	HandedOffTo    string   `json:"handed_off_to,omitempty"`
	// CapableOverride 는 coordinator_capable=false 카드에 운영자가 force 로 지휘권을 넘긴 사실이다(#103).
	CapableOverride bool `json:"coordinator_capable_override,omitempty"`
	// Warnings 는 선점·이양 시 발생한 경고다. coord.json 에는 저장하지 않고 응답에만 싣는다(#103).
	Warnings []string `json:"warnings,omitempty"`
	// 부지휘자·승계 목록·2단계 인계는 #107 에서 추가된 필드다.
	Deputy           string          `json:"deputy,omitempty"`
	DeputyAssignedBy string          `json:"deputy_assigned_by,omitempty"`
	DeputyUpdatedAt  float64         `json:"deputy_updated_at,omitempty"`
	SuccessionOrder  []string        `json:"succession_order,omitempty"`
	PendingHandoff   *PendingHandoff `json:"pending_handoff,omitempty"`
}

// CoordinatorClaimOptions 는 ClaimCoordinatorWithOptions 의 입력이다(#103).
type CoordinatorClaimOptions struct {
	AgentID            string
	ExpectedTerm       uint64
	TTL                time.Duration
	Reason             string
	ActiveAgents       []string
	Force              bool
	CapableOverride    bool
	Eligible           map[string]AgentEligibility
	FallbackSuccession []string
}

// CoordinatorHandoffOptions 는 HandoffCoordinatorWithOptions 의 입력이다(#103).
type CoordinatorHandoffOptions struct {
	FromAgent       string
	ToAgent         string
	ExpectedTerm    uint64
	Reason          string
	TTL             time.Duration
	ActiveAgents    []string
	CapableOverride bool
}

// GetCoordinator 는 coord.json에 기록된 오케스트레이터 지휘 리스를 반환한다(없으면 nil).
func (b *Board) GetCoordinator() (*CoordinatorLease, error) {
	if err := b.ensureCoordMigrated(); err != nil {
		return nil, err
	}
	var out *CoordinatorLease
	err := b.withCoordLock(func() error {
		lease, _, err := b.loadCoordFile()
		if err != nil {
			return err
		}
		out = cloneCoordinator(lease)
		return nil
	})
	return out, err
}

// AssignCoordinator 는 운영자(user)가 특정 에이전트를 지휘자로 즉시 지정한다(#105 규칙 2).
// 기존 지휘자 리스는 그 자리에서 끝나고 term+1, assigned_by: user 와 원문 사유를 기록한다.
func (b *Board) AssignCoordinator(actor, agentID, reason string, ttl time.Duration, activeAgents []string) (CoordinatorLease, error) {
	if actor != "user" {
		return CoordinatorLease{}, fmt.Errorf("지휘자 직접 지정은 운영자(user)만 가능함(요청=%s): %w", actor, ErrCoordForbidden)
	}
	if !isValidSlug(agentID) || agentID == "user" {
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
		st, _, err := b.loadCoordState()
		if err != nil {
			return err
		}
		now := nowSeconds()
		var curTerm uint64
		prevLeader := ""
		var deputy, deputyBy string
		var deputyAt float64
		var succession []string
		baseAgents := activeAgents
		if st.Coordinator != nil {
			curTerm = st.Coordinator.Term
			prevLeader = st.Coordinator.Leader
			deputy = st.Coordinator.Deputy
			deputyBy = st.Coordinator.DeputyAssignedBy
			deputyAt = st.Coordinator.DeputyUpdatedAt
			succession = slices.Clone(st.Coordinator.SuccessionOrder)
			if len(baseAgents) == 0 {
				baseAgents = st.Coordinator.ActiveAgents
			}
		}
		next := CoordinatorLease{
			Leader:           agentID,
			Term:             curTerm + 1,
			LeaseUntil:       now + ttl.Seconds(),
			UpdatedAt:        now,
			LastHeartbeat:    now,
			PreviousLeader:   prevLeader,
			AssignedBy:       actor,
			Reason:           strings.TrimSpace(reason),
			ActiveAgents:     cleanAgents(baseAgents, agentID),
			Deputy:           deputy,
			DeputyAssignedBy: deputyBy,
			DeputyUpdatedAt:  deputyAt,
			SuccessionOrder:  succession,
		}
		st.Coordinator = &next
		if err := b.saveCoordState(st); err != nil {
			return err
		}
		out = *cloneCoordinator(&next)
		return nil
	})
	return out, err
}

// ClaimCoordinator 는 공석·만료·박탈·개방 이양 상태에서 승계 규칙을 통과한 에이전트에게만 term+1 리스를 부여한다(#105).
// 활성 리스에 대한 claim 과 비지휘자의 force 요청은 모두 거절한다.
func (b *Board) ClaimCoordinator(agentID string, expectedTerm uint64, ttl time.Duration, reason string, activeAgents []string, force bool, eligible map[string]AgentEligibility, fallbackSuccession []string) (CoordinatorLease, error) {
	return b.ClaimCoordinatorWithOptions(CoordinatorClaimOptions{
		AgentID:            agentID,
		ExpectedTerm:       expectedTerm,
		TTL:                ttl,
		Reason:             reason,
		ActiveAgents:       activeAgents,
		Force:              force,
		Eligible:           eligible,
		FallbackSuccession: fallbackSuccession,
	})
}

// ClaimCoordinatorWithOptions 는 확장 옵션(CapableOverride 등)을 포함해 새 지휘권 리스를 부여한다(#103·#105).
func (b *Board) ClaimCoordinatorWithOptions(opts CoordinatorClaimOptions) (CoordinatorLease, error) {
	if !isValidSlug(opts.AgentID) || opts.AgentID == "user" {
		return CoordinatorLease{}, fmt.Errorf("%q: %w", opts.AgentID, ErrInvalidAgentID)
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = DefaultLeaseTTL
	}
	if err := b.ensureCoordMigrated(); err != nil {
		return CoordinatorLease{}, err
	}
	var out CoordinatorLease
	err := b.withCoordLock(func() error {
		st, _, err := b.loadCoordState()
		if err != nil {
			return err
		}
		nowTime := time.Now()
		now := float64(nowTime.UnixNano()) / 1e9
		// 비지휘자의 force 승계는 유효한 리스에 대한 탈취이므로 거절한다(#105 규칙 1).
		// 선점 자체가 필요 없는 경우(공석·만료·박탈·개방 이양·같은 지휘자)에는 force 를 무시한다.
		if opts.Force && st.Coordinator != nil && st.Coordinator.Leader != opts.AgentID && CoordinatorStatus(st.Coordinator, nowTime) == "active" {
			return fmt.Errorf("요청=%s: %w", opts.AgentID, ErrForceForbidden)
		}
		assignedBy, err := validateClaim(st.Coordinator, st.Policy, opts.AgentID, opts.ExpectedTerm, nowTime, opts.Eligible, opts.FallbackSuccession)
		if err != nil {
			return err
		}
		var curTerm uint64
		prevLeader := ""
		var deputy, deputyBy string
		var deputyAt float64
		var succession []string
		baseAgents := opts.ActiveAgents
		if st.Coordinator != nil {
			curTerm = st.Coordinator.Term
			prevLeader = st.Coordinator.Leader
			deputy = st.Coordinator.Deputy
			deputyBy = st.Coordinator.DeputyAssignedBy
			deputyAt = st.Coordinator.DeputyUpdatedAt
			succession = slices.Clone(st.Coordinator.SuccessionOrder)
			if len(baseAgents) == 0 {
				baseAgents = st.Coordinator.ActiveAgents
			}
		}
		next := CoordinatorLease{
			Leader:           opts.AgentID,
			Term:             curTerm + 1,
			LeaseUntil:       now + ttl.Seconds(),
			UpdatedAt:        now,
			LastHeartbeat:    now,
			PreviousLeader:   prevLeader,
			AssignedBy:       assignedBy,
			Reason:           strings.TrimSpace(opts.Reason),
			ActiveAgents:     cleanAgents(baseAgents, opts.AgentID),
			CapableOverride:  opts.CapableOverride,
			Deputy:           deputy,
			DeputyAssignedBy: deputyBy,
			DeputyUpdatedAt:  deputyAt,
			SuccessionOrder:  succession,
		}
		st.Coordinator = &next
		if err := b.saveCoordState(st); err != nil {
			return err
		}
		out = *cloneCoordinator(&next)
		return nil
	})
	return out, err
}

// RenewCoordinator 는 현 지휘자가 동일 term 으로 자신의 유효한 리스 만료 시각과 heartbeat 시각을 연장한다.
func (b *Board) RenewCoordinator(agentID string, expectedTerm uint64, ttl time.Duration) (CoordinatorLease, error) {
	if !isValidSlug(agentID) || agentID == "user" {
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
		st, _, err := b.loadCoordState()
		if err != nil {
			return err
		}
		now := nowSeconds()
		if err := validateLeaderCAS(st.Coordinator, agentID, expectedTerm, now); err != nil {
			return err
		}
		st.Coordinator.LeaseUntil = now + ttl.Seconds()
		st.Coordinator.UpdatedAt = now
		st.Coordinator.LastHeartbeat = now
		if err := b.saveCoordState(st); err != nil {
			return err
		}
		out = *cloneCoordinator(st.Coordinator)
		return nil
	})
	return out, err
}

// HandoffCoordinator 는 현 지휘자가 유효한 리스를 정상 이양(권한 부여)한다.
// toAgent 가 지정되면 즉시 해당 에이전트로 term+1 리스를 넘기고, 비어 있으면 개방 이양("*")으로 만료시킨다.
func (b *Board) HandoffCoordinator(fromAgent, toAgent string, expectedTerm uint64, reason string, ttl time.Duration) (CoordinatorLease, error) {
	return b.HandoffCoordinatorWithOptions(CoordinatorHandoffOptions{
		FromAgent:    fromAgent,
		ToAgent:      toAgent,
		ExpectedTerm: expectedTerm,
		Reason:       reason,
		TTL:          ttl,
	})
}

// HandoffCoordinatorWithOptions 는 확장 옵션(ActiveAgents·CapableOverride)을 포함해 리스를 이양한다(#103).
func (b *Board) HandoffCoordinatorWithOptions(opts CoordinatorHandoffOptions) (CoordinatorLease, error) {
	if !isValidSlug(opts.FromAgent) || opts.FromAgent == "user" {
		return CoordinatorLease{}, fmt.Errorf("%q: %w", opts.FromAgent, ErrInvalidAgentID)
	}
	if opts.ToAgent != "" && (!isValidSlug(opts.ToAgent) || opts.ToAgent == "user") {
		return CoordinatorLease{}, fmt.Errorf("%q: %w", opts.ToAgent, ErrInvalidAgentID)
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = DefaultLeaseTTL
	}
	if err := b.ensureCoordMigrated(); err != nil {
		return CoordinatorLease{}, err
	}
	var out CoordinatorLease
	err := b.withCoordLock(func() error {
		st, _, err := b.loadCoordState()
		if err != nil {
			return err
		}
		now := nowSeconds()
		if err := validateLeaderCAS(st.Coordinator, opts.FromAgent, opts.ExpectedTerm, now); err != nil {
			return err
		}
		cur := st.Coordinator
		var next CoordinatorLease
		if opts.ToAgent != "" {
			agentsList := cur.ActiveAgents
			if len(opts.ActiveAgents) > 0 {
				agentsList = opts.ActiveAgents
			}
			next = CoordinatorLease{
				Leader:           opts.ToAgent,
				Term:             cur.Term + 1,
				LeaseUntil:       now + ttl.Seconds(),
				UpdatedAt:        now,
				LastHeartbeat:    now,
				PreviousLeader:   opts.FromAgent,
				AssignedBy:       "handoff",
				Reason:           strings.TrimSpace(opts.Reason),
				ActiveAgents:     cleanAgents(agentsList, opts.ToAgent),
				CapableOverride:  opts.CapableOverride,
				Deputy:           cur.Deputy,
				DeputyAssignedBy: cur.DeputyAssignedBy,
				DeputyUpdatedAt:  cur.DeputyUpdatedAt,
				SuccessionOrder:  slices.Clone(cur.SuccessionOrder),
			}
		} else {
			next = CoordinatorLease{
				Leader:           opts.FromAgent,
				Term:             cur.Term,
				LeaseUntil:       0,
				UpdatedAt:        now,
				LastHeartbeat:    cur.EffectiveHeartbeat(),
				PreviousLeader:   cur.PreviousLeader,
				AssignedBy:       cur.AssignedBy,
				Reason:           strings.TrimSpace(opts.Reason),
				ActiveAgents:     slices.Clone(cur.ActiveAgents),
				HandedOffTo:      "*",
				Deputy:           cur.Deputy,
				DeputyAssignedBy: cur.DeputyAssignedBy,
				DeputyUpdatedAt:  cur.DeputyUpdatedAt,
				SuccessionOrder:  slices.Clone(cur.SuccessionOrder),
			}
		}
		st.Coordinator = &next
		if err := b.saveCoordState(st); err != nil {
			return err
		}
		out = *cloneCoordinator(&next)
		return nil
	})
	return out, err
}
