package board

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

var (
	// ErrCoordForbidden 는 운영자(user) 또는 현 지휘자 권한이 필요한 변경을 권한 없는 주체가 시도할 때 반환한다(#105).
	ErrCoordForbidden = errors.New("지휘권 변경 권한이 없음")
	// ErrForceForbidden 는 비지휘자가 force 강제 승계를 시도할 때 반환한다(#105).
	ErrForceForbidden = errors.New("비지휘자의 강제 승계(force)는 허용되지 않음 (운영자 assign 또는 현 지휘자 handoff 필요)")
	// ErrSuccessionDenied 는 공석·만료 상태에서 승계 자격을 통과하지 못한 에이전트가 claim 을 시도할 때 반환한다(#105).
	ErrSuccessionDenied = errors.New("승계 규칙(지정 부지휘자 또는 승인 승계 목록 1순위·등록·가용·지휘 가능)을 충족하지 못함")
	// ErrRevokedLeaderCannotReclaim 는 3분 부재로 박탈된 전임 지휘자가 claim 으로 자동 복귀하려 할 때 반환한다(#105).
	ErrRevokedLeaderCannotReclaim = errors.New("부재로 박탈된 전임 지휘자는 자동으로 복귀할 수 없음 (handoff 또는 운영자 assign 필요)")
	// ErrLeaseRevoked 는 박탈된 리스를 renew·handoff 하려 할 때 반환한다(#105).
	ErrLeaseRevoked = errors.New("박탈된 지휘권 리스는 갱신·이양할 수 없음")
)

// CoordinatorPolicy 는 부지휘자 지정과 운영자 사전 승인 승계 우선순위 목록이다(#105).
type CoordinatorPolicy struct {
	Deputy              string   `json:"deputy,omitempty"`
	DeputyUpdatedBy     string   `json:"deputy_updated_by,omitempty"`
	DeputyUpdatedAt     string   `json:"deputy_updated_at,omitempty"`
	DeputyReason        string   `json:"deputy_reason,omitempty"`
	ApprovedSuccession  []string `json:"approved_succession,omitempty"`
	SuccessionUpdatedBy string   `json:"succession_updated_by,omitempty"`
	SuccessionUpdatedAt string   `json:"succession_updated_at,omitempty"`
}

// AgentHeartbeat 는 에이전트가 heartbeat/renew 에 실어 보고한 최근 가용성 상태다(#105).
type AgentHeartbeat struct {
	AgentID      string  `json:"agent_id"`
	Availability string  `json:"availability,omitempty"`
	ResumeAt     string  `json:"resume_at,omitempty"`
	StatusReason string  `json:"status_reason,omitempty"`
	UpdatedAt    float64 `json:"updated_at"`
}

// AgentEligibility 는 승계 규칙 판정에 쓰는 에이전트의 등록·가용·지휘 가능 여부다(#105).
type AgentEligibility struct {
	Registered         bool
	Available          bool
	CoordinatorCapable bool
}

// GetCoordinatorPolicy 는 coord.json 에 저장된 부지휘자·승인 승계 목록을 반환한다.
func (b *Board) GetCoordinatorPolicy() (CoordinatorPolicy, error) {
	if err := b.ensureCoordMigrated(); err != nil {
		return CoordinatorPolicy{}, err
	}
	var out CoordinatorPolicy
	err := b.withCoordLock(func() error {
		st, _, err := b.loadCoordState()
		if err != nil {
			return err
		}
		if st.Policy != nil {
			out = *clonePolicy(st.Policy)
		}
		return nil
	})
	return out, err
}

// GetCoordinatorHeartbeats 는 에이전트별 최근 heartbeat 가용성 스냅샷을 반환한다.
func (b *Board) GetCoordinatorHeartbeats() (map[string]AgentHeartbeat, error) {
	if err := b.ensureCoordMigrated(); err != nil {
		return nil, err
	}
	var out map[string]AgentHeartbeat
	err := b.withCoordLock(func() error {
		st, _, err := b.loadCoordState()
		if err != nil {
			return err
		}
		out = cloneHeartbeats(st.Heartbeats)
		return nil
	})
	return out, err
}

// SetCoordinatorDeputy 는 지정 부지휘자를 설정하거나 비운다(운영자 user 또는 활성 지휘자 전용).
func (b *Board) SetCoordinatorDeputy(actor, deputy, reason string) (CoordinatorPolicy, error) {
	if actor == "" {
		return CoordinatorPolicy{}, fmt.Errorf("부지휘자 지정: %w", ErrCoordForbidden)
	}
	deputy = strings.TrimSpace(deputy)
	if deputy != "" && (!isValidSlug(deputy) || deputy == "user") {
		return CoordinatorPolicy{}, fmt.Errorf("%q: %w", deputy, ErrInvalidAgentID)
	}
	if err := b.ensureCoordMigrated(); err != nil {
		return CoordinatorPolicy{}, err
	}
	var out CoordinatorPolicy
	err := b.withCoordLock(func() error {
		st, _, err := b.loadCoordState()
		if err != nil {
			return err
		}
		if actor != "user" {
			if CoordinatorStatus(st.Coordinator, time.Now()) != "active" || st.Coordinator.Leader != actor {
				return fmt.Errorf("요청=%s: %w", actor, ErrCoordForbidden)
			}
		}
		if st.Policy == nil {
			st.Policy = &CoordinatorPolicy{}
		}
		st.Policy.Deputy = deputy
		st.Policy.DeputyUpdatedBy = actor
		st.Policy.DeputyUpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		st.Policy.DeputyReason = strings.TrimSpace(reason)
		if err := b.saveCoordState(st); err != nil {
			return err
		}
		out = *clonePolicy(st.Policy)
		return nil
	})
	return out, err
}

// SetApprovedSuccession 은 운영자(user)가 사전 승인한 승계 우선순위 목록을 저장한다(#105).
func (b *Board) SetApprovedSuccession(actor string, agentIDs []string) (CoordinatorPolicy, error) {
	if actor != "user" {
		return CoordinatorPolicy{}, fmt.Errorf("승인 승계 목록은 운영자(user)만 바꿀 수 있음(요청=%s): %w", actor, ErrCoordForbidden)
	}
	cleaned, err := validateSuccessionList(agentIDs)
	if err != nil {
		return CoordinatorPolicy{}, err
	}
	if err := b.ensureCoordMigrated(); err != nil {
		return CoordinatorPolicy{}, err
	}
	var out CoordinatorPolicy
	err = b.withCoordLock(func() error {
		st, _, err := b.loadCoordState()
		if err != nil {
			return err
		}
		if st.Policy == nil {
			st.Policy = &CoordinatorPolicy{}
		}
		st.Policy.ApprovedSuccession = cleaned
		st.Policy.SuccessionUpdatedBy = actor
		st.Policy.SuccessionUpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		if err := b.saveCoordState(st); err != nil {
			return err
		}
		out = *clonePolicy(st.Policy)
		return nil
	})
	return out, err
}

// RecordAgentHeartbeat 는 에이전트의 최근 heartbeat 시각과 가용성 메타데이터를 coord.json 에 기록한다.
func (b *Board) RecordAgentHeartbeat(agentID, availability, resumeAt, statusReason string) (AgentHeartbeat, error) {
	if !isValidSlug(agentID) || agentID == "user" {
		return AgentHeartbeat{}, fmt.Errorf("%q: %w", agentID, ErrInvalidAgentID)
	}
	if err := b.ensureCoordMigrated(); err != nil {
		return AgentHeartbeat{}, err
	}
	var out AgentHeartbeat
	err := b.withCoordLock(func() error {
		st, _, err := b.loadCoordState()
		if err != nil {
			return err
		}
		if st.Heartbeats == nil {
			st.Heartbeats = map[string]AgentHeartbeat{}
		}
		rec := AgentHeartbeat{
			AgentID:      agentID,
			Availability: strings.TrimSpace(availability),
			ResumeAt:     strings.TrimSpace(resumeAt),
			StatusReason: strings.TrimSpace(statusReason),
			UpdatedAt:    nowSeconds(),
		}
		st.Heartbeats[agentID] = rec
		if err := b.saveCoordState(st); err != nil {
			return err
		}
		out = rec
		return nil
	})
	return out, err
}

func isEligibleSuccessor(e AgentEligibility) bool {
	return e.Registered && e.Available && e.CoordinatorCapable
}

func pickSuccessor(policy *CoordinatorPolicy, eligible map[string]AgentEligibility, exclude string, fallbackSuccession []string) (string, string, bool) {
	if policy != nil && policy.Deputy != "" && policy.Deputy != exclude {
		if isEligibleSuccessor(eligible[policy.Deputy]) {
			return policy.Deputy, "deputy", true
		}
	}
	list := fallbackSuccession
	if policy != nil && len(policy.ApprovedSuccession) > 0 {
		list = policy.ApprovedSuccession
	}
	for _, id := range list {
		if id == "" || id == exclude {
			continue
		}
		if isEligibleSuccessor(eligible[id]) {
			return id, "approved_succession", true
		}
	}
	return "", "", false
}

func absentLeader(cur *CoordinatorLease) string {
	if cur != nil && cur.Revoked == "absent" {
		return cur.Leader
	}
	return ""
}

// EffectiveSuccession 은 coord.json 의 승인 목록이 있으면 그것을, 없으면 fallback 목록을 돌려준다.
func EffectiveSuccession(policy CoordinatorPolicy, fallback []string) []string {
	if len(policy.ApprovedSuccession) > 0 {
		return slices.Clone(policy.ApprovedSuccession)
	}
	return slices.Clone(fallback)
}
