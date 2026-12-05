package board

import (
	"fmt"
	"strings"
	"time"
)

// EffectiveHeartbeat 는 마지막 heartbeat 시각(없으면 UpdatedAt)을 Unix 초로 반환한다.
func (l *CoordinatorLease) EffectiveHeartbeat() float64 {
	if l == nil {
		return 0
	}
	if l.LastHeartbeat > 0 {
		return l.LastHeartbeat
	}
	return l.UpdatedAt
}

// CoordinatorStatus 는 리스 상태를 vacant, active, expired, handed_off, revoked 가운데 하나로 돌려준다.
func CoordinatorStatus(lease *CoordinatorLease, now time.Time) string {
	if lease == nil || lease.Leader == "" {
		return "vacant"
	}
	if lease.Revoked != "" {
		return "revoked"
	}
	if lease.HandedOffTo != "" {
		return "handed_off"
	}
	if float64(now.UnixNano())/1e9 >= lease.LeaseUntil {
		return "expired"
	}
	return "active"
}

// AbsenceResult 는 지휘자 부재 감지·박탈·자동 승계 실행 결과다(#105).
type AbsenceResult struct {
	Revoked          bool              `json:"revoked"`
	AbsentLeader     string            `json:"absent_leader,omitempty"`
	AbsentTerm       uint64            `json:"absent_term,omitempty"`
	RevokedLease     *CoordinatorLease `json:"revoked_lease,omitempty"`
	Succeeded        bool              `json:"succeeded"`
	NewLease         *CoordinatorLease `json:"new_lease,omitempty"`
	SuccessionSource string            `json:"succession_source,omitempty"`
}

// RevokeIfAbsent 는 현 지휘자의 마지막 heartbeat 이후 absentAfter 가 지났으면 자동 승계 없이 박탈만 기록한다.
func (b *Board) RevokeIfAbsent(now time.Time, absentAfter time.Duration) (AbsenceResult, error) {
	return b.enforceAbsence(now, absentAfter, 0, nil, nil, false)
}

// EnforceAbsenceAndSucceed 는 현 지휘자의 마지막 heartbeat 이후 absentAfter 가 지났으면
// 리스를 revoked: absent 로 박탈하고, 승계 규칙(지정 부지휘자 → 승인 우선순위 목록)에 따라
// 적격 1순위 후보에게 term+1 지휘권을 넘긴다. 적격 후보가 없으면 박탈(공석) 상태로 저장한다(#105).
func (b *Board) EnforceAbsenceAndSucceed(now time.Time, absentAfter, ttl time.Duration, eligible map[string]AgentEligibility, fallbackSuccession []string) (AbsenceResult, error) {
	return b.enforceAbsence(now, absentAfter, ttl, eligible, fallbackSuccession, true)
}

func (b *Board) enforceAbsence(now time.Time, absentAfter, ttl time.Duration, eligible map[string]AgentEligibility, fallbackSuccession []string, autoSucceed bool) (AbsenceResult, error) {
	if absentAfter <= 0 {
		absentAfter = DefaultCoordinatorAbsentAfter
	}
	if ttl <= 0 {
		ttl = DefaultLeaseTTL
	}
	if err := b.ensureCoordMigrated(); err != nil {
		return AbsenceResult{}, err
	}
	var out AbsenceResult
	err := b.withCoordLock(func() error {
		st, _, err := b.loadCoordState()
		if err != nil {
			return err
		}
		if st.Coordinator == nil || CoordinatorStatus(st.Coordinator, now) != "active" {
			return nil
		}
		nowSec := float64(now.UnixNano()) / 1e9
		if nowSec-st.Coordinator.EffectiveHeartbeat() < absentAfter.Seconds() {
			return nil
		}
		absent := st.Coordinator.Leader
		term := st.Coordinator.Term
		revoked := buildRevokedLease(st.Coordinator, nowSec, absentAfter)
		out = AbsenceResult{
			Revoked:      true,
			AbsentLeader: absent,
			AbsentTerm:   term,
			RevokedLease: cloneCoordinator(&revoked),
		}
		if autoSucceed {
			if winner, source, ok := pickSuccessor(st.Policy, eligible, absent, fallbackSuccession); ok {
				next := CoordinatorLease{
					Leader:         winner,
					Term:           term + 1,
					LeaseUntil:     nowSec + ttl.Seconds(),
					UpdatedAt:      nowSec,
					LastHeartbeat:  nowSec,
					PreviousLeader: absent,
					AssignedBy:     "succession",
					Reason:         fmt.Sprintf("지휘자 %s 부재(%s) 박탈 후 %s 승계(%s)", absent, absentAfter, winner, source),
					ActiveAgents:   cleanAgents(st.Coordinator.ActiveAgents, winner),
				}
				st.Coordinator = &next
				if err := b.saveCoordState(st); err != nil {
					return err
				}
				out.Succeeded = true
				out.NewLease = cloneCoordinator(&next)
				out.SuccessionSource = source
				return nil
			}
		}
		st.Coordinator = &revoked
		return b.saveCoordState(st)
	})
	return out, err
}

func buildRevokedLease(cur *CoordinatorLease, nowSec float64, absentAfter time.Duration) CoordinatorLease {
	revoked := *cloneCoordinator(cur)
	revoked.LeaseUntil = 0
	revoked.UpdatedAt = nowSec
	revoked.Revoked = "absent"
	revoked.RevokedAt = nowSec
	revoked.Reason = fmt.Sprintf("지휘자 %s 부재(%s 무응답)로 권한 박탈", cur.Leader, absentAfter)
	return revoked
}

func validateLeaderCAS(cur *CoordinatorLease, agentID string, expectedTerm uint64, now float64) error {
	if cur == nil || cur.Leader != agentID {
		return fmt.Errorf("요청=%s: %w", agentID, ErrNotCoordinator)
	}
	if cur.Term != expectedTerm {
		return fmt.Errorf("현재=%d, 요청=%d: %w", cur.Term, expectedTerm, ErrTermMismatch)
	}
	if cur.Revoked != "" {
		return fmt.Errorf("leader=%s, term=%d, revoked=%s: %w", cur.Leader, cur.Term, cur.Revoked, ErrLeaseRevoked)
	}
	if cur.HandedOffTo != "" {
		return fmt.Errorf("leader=%s, term=%d: %w", cur.Leader, cur.Term, ErrLeaseHandedOff)
	}
	if now >= cur.LeaseUntil {
		return fmt.Errorf("leader=%s, term=%d: %w", cur.Leader, cur.Term, ErrLeaseExpired)
	}
	return nil
}

func validateClaim(cur *CoordinatorLease, policy *CoordinatorPolicy, agentID string, expectedTerm uint64, now time.Time, eligible map[string]AgentEligibility, fallbackSuccession []string) (string, error) {
	var curTerm uint64
	if cur != nil {
		curTerm = cur.Term
	}
	if curTerm != expectedTerm {
		return "", fmt.Errorf("현재=%d, 요청=%d: %w", curTerm, expectedTerm, ErrTermMismatch)
	}
	if cur != nil {
		// 현 지휘자의 같은 임기 재선점은 리스 갱신과 같은 의미이므로 허용한다(#103 active_agents 갱신).
		if CoordinatorStatus(cur, now) == "active" && cur.Leader == agentID {
			return "self", nil
		}
		if CoordinatorStatus(cur, now) == "active" {
			return "", fmt.Errorf("leader=%s, term=%d: %w", cur.Leader, cur.Term, ErrLeaseActive)
		}
		if cur.Revoked == "absent" && cur.Leader == agentID {
			return "", fmt.Errorf("leader=%s, term=%d: %w", cur.Leader, cur.Term, ErrRevokedLeaderCannotReclaim)
		}
		if cur.HandedOffTo == agentID {
			return "handoff", nil
		}
	}
	winner, _, ok := pickSuccessor(policy, eligible, absentLeader(cur), fallbackSuccession)
	if !ok || winner != agentID {
		return "", fmt.Errorf("요청=%s, 승계후보=%q: %w", agentID, winner, ErrSuccessionDenied)
	}
	return "succession", nil
}

func cleanAgents(agents []string, include string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, a := range agents {
		if IsValidSlug(a) && !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	if IsValidSlug(include) && !seen[include] {
		out = append(out, include)
	}
	return out
}

func isValidSlug(id string) bool { return IsValidSlug(id) }

func IsValidSlug(id string) bool {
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

func validateSuccessionList(agentIDs []string) ([]string, error) {
	seen := map[string]bool{}
	out := make([]string, 0, len(agentIDs))
	for _, raw := range agentIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if !IsValidSlug(id) || id == "user" {
			return nil, fmt.Errorf("%q: %w", id, ErrInvalidAgentID)
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, nil
}
