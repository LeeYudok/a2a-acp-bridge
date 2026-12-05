package dispatch

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

const (
	maxExactFloat53    = float64(uint64(1) << 53)
	maxLeaseTTLSeconds = int64(math.MaxInt64 / int64(time.Second))
)

// ErrAgentIDRequired 는 익명 호출자가 리스를 변경하려 할 때 반환한다.
var ErrAgentIDRequired = errors.New("coord 변경에는 식별된 에이전트 ID가 필요함")

func (d *Dispatcher) callCoordinatorLease(ctx context.Context, args map[string]any) (any, error) {
	action := strArg(args, "action", "status")
	agentID := strArg(args, "agent_id", "")
	if agentID == "" {
		agentID = d.caller(args)
	}
	ttl, err := parseLeaseTTL(args, action)
	if err != nil {
		return nil, err
	}

	switch action {
	case "status":
		return d.coordStatus()
	case "check_absence":
		return d.CheckCoordinatorAbsence(time.Now())
	case "assign":
		return d.coordAssign(ctx, args, ttl)
	case "accept":
		if err := requireAgentID(action, agentID); err != nil {
			return nil, err
		}
		expectedTerm, err := parseExpectedTerm(args)
		if err != nil {
			return nil, err
		}
		return d.Board.AcceptHandoff(agentID, expectedTerm)
	case "succeed":
		if err := requireAgentID(action, agentID); err != nil {
			return nil, err
		}
		expectedTerm, err := parseExpectedTerm(args)
		if err != nil {
			return nil, err
		}
		return d.Board.SucceedCoordinator(agentID, expectedTerm, ttl, strArg(args, "reason", ""), func(id string) bool {
			return isEligibleCoordinator(ctx, id, true)
		})
	case "claim":
		return d.coordClaim(agentID, args, ttl)
	case "renew":
		return d.coordRenew(agentID, args, ttl)
	case "heartbeat":
		return d.coordHeartbeat(agentID, args, ttl)
	case "handoff":
		return d.coordHandoff(agentID, args, ttl)
	case "set_deputy":
		return d.coordSetDeputy(ctx, args)
	case "set_succession":
		return d.coordSetSuccession(ctx, args)
	default:
		return nil, fmt.Errorf("a2a_coordinator_lease: 알 수 없는 action %q (status|assign|claim|renew|heartbeat|handoff|accept|succeed|set_deputy|set_succession|check_absence)", action)
	}
}

func (d *Dispatcher) coordStatus() (any, error) {
	if _, err := d.CheckCoordinatorAbsence(time.Now()); err != nil {
		return nil, err
	}
	lease, err := d.Board.GetCoordinator()
	if err != nil {
		return nil, err
	}
	policy, err := d.Board.GetCoordinatorPolicy()
	if err != nil {
		return nil, err
	}
	cfg, err := loadJobsConfig()
	if err != nil {
		return nil, err
	}
	absentAfter, err := cfg.coordinatorAbsentAfter()
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"coordinator":          lease,
		"status":               board.CoordinatorStatus(lease, time.Now()),
		"policy":               policy,
		"absent_after_seconds": int(absentAfter / time.Second),
	}, nil
}

func (d *Dispatcher) coordAssign(ctx context.Context, args map[string]any, ttl time.Duration) (any, error) {
	actor := d.PrivilegedActor(ctx)
	target := strArg(args, "to_agent", "")
	if target == "" {
		target = strArg(args, "agent_id", "")
	}
	if target == "" {
		return nil, fmt.Errorf("a2a_coordinator_lease assign: 대상 에이전트(to_agent)가 필요합니다")
	}
	reason := strArg(args, "reason", "")
	lease, err := d.Board.AssignCoordinator(actor, target, reason, ttl, strSliceArg(args, "active_agents"))
	if err != nil {
		return nil, err
	}
	msg := fmt.Sprintf("운영자(user) 지휘자 직접 지정: %s(term %d, assigned_by: user)", lease.Leader, lease.Term)
	if lease.Reason != "" {
		msg += " — " + lease.Reason
	}
	d.announceCoordinatorChange(agents.User, msg, false)
	return lease, nil
}

func (d *Dispatcher) coordClaim(agentID string, args map[string]any, ttl time.Duration) (any, error) {
	if err := requireAgentID("claim", agentID); err != nil {
		return nil, err
	}
	expectedTerm, err := parseExpectedTerm(args)
	if err != nil {
		return nil, err
	}
	if boolArg(args, "force", false) {
		return nil, fmt.Errorf("요청=%s: %w", agentID, board.ErrForceForbidden)
	}
	cfg, err := loadJobsConfig()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if _, err := d.revokeIfAbsentOnly(now, cfg); err != nil {
		return nil, err
	}
	eligible := d.coordinatorEligibility(now)
	lease, err := d.Board.ClaimCoordinator(
		agentID,
		expectedTerm,
		ttl,
		strArg(args, "reason", ""),
		strSliceArg(args, "active_agents"),
		false,
		eligible,
		cfg.CoordinatorSuccession,
	)
	if err != nil {
		return nil, err
	}
	msg := fmt.Sprintf("지휘권 승계 완료: %s(term %d, assigned_by: %s)", lease.Leader, lease.Term, lease.AssignedBy)
	if lease.Reason != "" {
		msg += " — " + lease.Reason
	}
	d.announceCoordinatorChange(lease.Leader, msg, false)
	return lease, nil
}

func (d *Dispatcher) coordRenew(agentID string, args map[string]any, ttl time.Duration) (any, error) {
	if err := requireAgentID("renew", agentID); err != nil {
		return nil, err
	}
	expectedTerm, err := parseExpectedTerm(args)
	if err != nil {
		return nil, err
	}
	if _, err := d.CheckCoordinatorAbsence(time.Now()); err != nil {
		return nil, err
	}
	avail, err := validateAvailabilityInput(strArg(args, "availability", ""))
	if err != nil {
		return nil, err
	}
	lease, err := d.Board.RenewCoordinator(agentID, expectedTerm, ttl)
	if err != nil {
		return nil, err
	}
	if avail != "" || strArg(args, "resume_at", "") != "" || strArg(args, "status_reason", "") != "" {
		_, _ = d.Board.RecordAgentHeartbeat(agentID, avail, strArg(args, "resume_at", ""), strArg(args, "status_reason", ""))
	}
	return lease, nil
}

func (d *Dispatcher) coordHeartbeat(agentID string, args map[string]any, ttl time.Duration) (any, error) {
	if err := requireAgentID("heartbeat", agentID); err != nil {
		return nil, err
	}
	if _, err := d.CheckCoordinatorAbsence(time.Now()); err != nil {
		return nil, err
	}
	avail, err := validateAvailabilityInput(strArg(args, "availability", ""))
	if err != nil {
		return nil, err
	}
	hb, err := d.Board.RecordAgentHeartbeat(agentID, avail, strArg(args, "resume_at", ""), strArg(args, "status_reason", ""))
	if err != nil {
		return nil, err
	}
	resp := map[string]any{"heartbeat": hb}
	cur, err := d.Board.GetCoordinator()
	if err != nil {
		return nil, err
	}
	if cur != nil && cur.Leader == agentID && board.CoordinatorStatus(cur, time.Now()) == "active" {
		term := cur.Term
		if _, hasTerm := args["expected_term"]; hasTerm {
			term, err = parseExpectedTerm(args)
			if err != nil {
				return nil, err
			}
		}
		renewed, err := d.Board.RenewCoordinator(agentID, term, ttl)
		if err != nil {
			return nil, err
		}
		resp["coordinator"] = renewed
	}
	return resp, nil
}

func (d *Dispatcher) coordHandoff(agentID string, args map[string]any, ttl time.Duration) (any, error) {
	if err := requireAgentID("handoff", agentID); err != nil {
		return nil, err
	}
	expectedTerm, err := parseExpectedTerm(args)
	if err != nil {
		return nil, err
	}
	if _, err := d.CheckCoordinatorAbsence(time.Now()); err != nil {
		return nil, err
	}
	toAgent := strArg(args, "to_agent", "")
	lease, err := d.Board.HandoffCoordinator(agentID, toAgent, expectedTerm, strArg(args, "reason", ""), ttl)
	if err != nil {
		return nil, err
	}
	var msg string
	if toAgent != "" {
		msg = fmt.Sprintf("지휘권 이양: %s → %s(term %d)", agentID, lease.Leader, lease.Term)
	} else {
		msg = fmt.Sprintf("지휘권 개방 이양: %s(term %d, 승계 규칙에 따라 인계 대기)", agentID, lease.Term)
	}
	if lease.Reason != "" {
		msg += " — " + lease.Reason
	}
	d.announceCoordinatorChange(agentID, msg, false)
	return lease, nil
}

func (d *Dispatcher) coordSetDeputy(ctx context.Context, args map[string]any) (any, error) {
	actor := d.PrivilegedActor(ctx)
	deputy := strArg(args, "to_agent", "")
	if deputy != "" {
		if err := validateRegisteredAgent(deputy); err != nil {
			return nil, err
		}
	}
	return d.Board.SetCoordinatorDeputy(actor, deputy, strArg(args, "reason", ""))
}

func (d *Dispatcher) coordSetSuccession(ctx context.Context, args map[string]any) (any, error) {
	actor := d.PrivilegedActor(ctx)
	list := strSliceArg(args, "succession")
	if len(list) == 0 {
		list = strSliceArg(args, "active_agents")
	}
	for _, id := range list {
		if err := validateRegisteredAgent(id); err != nil {
			return nil, err
		}
	}
	return d.Board.SetApprovedSuccession(actor, list)
}
