package dispatch

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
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
		return d.statusCoordinatorLease()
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
		return d.claimCoordinatorLease(agentID, ttl, args)
	case "renew":
		return d.renewCoordinatorLease(agentID, ttl, args)
	case "heartbeat":
		return d.coordHeartbeat(agentID, args, ttl)
	case "handoff":
		return d.handoffCoordinatorLease(agentID, ttl, args)
	case "set_deputy":
		return d.coordSetDeputy(ctx, args)
	case "set_succession":
		return d.coordSetSuccession(ctx, args)
	default:
		return nil, fmt.Errorf("a2a_coordinator_lease: 알 수 없는 action %q (status|assign|claim|renew|heartbeat|handoff|accept|succeed|set_deputy|set_succession|check_absence)", action)
	}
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
	if lease.CapableOverride {
		lease.Warnings = append(lease.Warnings, fmt.Sprintf("coordinator_capable=false 대상 %q 에 force 우회로 지휘권을 부여했습니다 (사유: %s)", target, strings.TrimSpace(reason)))
	}
	msg := fmt.Sprintf("운영자(user) 지휘자 직접 지정: %s(term %d, assigned_by: user)", lease.Leader, lease.Term)
	if lease.Reason != "" {
		msg += " — " + lease.Reason
	}
	d.broadcastCoordinatorNotice(agents.User, msg, false)
	return lease, nil
}

func (d *Dispatcher) statusCoordinatorLease() (any, error) {
	now := time.Now()
	if _, err := d.CheckCoordinatorAbsence(now); err != nil {
		return nil, err
	}
	d.checkCoordinatorExpiry(now)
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
	resp := map[string]any{
		"coordinator":          lease,
		"status":               board.CoordinatorStatus(lease, now),
		"source":               "coord.json",
		"policy":               policy,
		"absent_after_seconds": int(absentAfter / time.Second),
	}
	if lease != nil {
		if _, warns := resolveActiveAgents(lease.ActiveAgents, lease.Leader); len(warns) > 0 {
			resp["warnings"] = warns
		}
	}
	return resp, nil
}

func (d *Dispatcher) claimCoordinatorLease(agentID string, ttl time.Duration, args map[string]any) (any, error) {
	if err := requireAgentID("claim", agentID); err != nil {
		return nil, err
	}
	expectedTerm, err := parseExpectedTerm(args)
	if err != nil {
		return nil, err
	}
	reason := strArg(args, "reason", "")
	force := boolArg(args, "force", false)
	override, err := checkCoordinatorCapable("claim", agentID, force, reason)
	if err != nil {
		return nil, err
	}
	cfg, err := loadJobsConfig()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if _, err := d.revokeIfAbsentOnly(now, cfg); err != nil {
		return nil, err
	}
	activeAgents, warns := resolveActiveAgents(strSliceArg(args, "active_agents"), agentID)
	if override {
		warns = append(warns, fmt.Sprintf("coordinator_capable=false 대상 %q 에 force 우회로 지휘권을 부여했습니다 (사유: %s)", agentID, strings.TrimSpace(reason)))
	}
	lease, err := d.Board.ClaimCoordinatorWithOptions(board.CoordinatorClaimOptions{
		AgentID:            agentID,
		ExpectedTerm:       expectedTerm,
		TTL:                ttl,
		Reason:             reason,
		ActiveAgents:       activeAgents,
		Force:              force,
		CapableOverride:    override,
		Eligible:           d.coordinatorEligibility(now),
		FallbackSuccession: cfg.CoordinatorSuccession,
	})
	if err != nil {
		return nil, err
	}
	lease.Warnings = warns
	d.announceCoordinatorChange("claim", agentID, lease)
	return lease, nil
}

func (d *Dispatcher) renewCoordinatorLease(agentID string, ttl time.Duration, args map[string]any) (any, error) {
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
	if errors.Is(err, board.ErrLeaseExpired) {
		d.checkCoordinatorExpiry(time.Now())
	}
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

func (d *Dispatcher) handoffCoordinatorLease(agentID string, ttl time.Duration, args map[string]any) (any, error) {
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
	reason := strArg(args, "reason", "")
	force := boolArg(args, "force", false)
	override, activeAgents, warns, err := d.prepareHandoffTarget(toAgent, force, reason, strSliceArg(args, "active_agents"))
	if err != nil {
		return nil, err
	}
	lease, err := d.Board.HandoffCoordinatorWithOptions(board.CoordinatorHandoffOptions{
		FromAgent:       agentID,
		ToAgent:         toAgent,
		ExpectedTerm:    expectedTerm,
		Reason:          reason,
		TTL:             ttl,
		ActiveAgents:    activeAgents,
		CapableOverride: override,
	})
	if err != nil {
		if errors.Is(err, board.ErrLeaseExpired) {
			d.checkCoordinatorExpiry(time.Now())
		}
		return nil, err
	}
	lease.Warnings = warns
	d.announceCoordinatorChange("handoff", agentID, lease)
	return lease, nil
}

func (d *Dispatcher) prepareHandoffTarget(toAgent string, force bool, reason string, requested []string) (bool, []string, []string, error) {
	if toAgent == "" {
		return false, nil, nil, nil
	}
	override, err := checkCoordinatorCapable("handoff", toAgent, force, reason)
	if err != nil {
		return false, nil, nil, err
	}
	var warns []string
	if override {
		warns = append(warns, fmt.Sprintf("coordinator_capable=false 대상 %q 에 force 우회로 지휘권을 이양했습니다 (사유: %s)", toAgent, strings.TrimSpace(reason)))
	}
	if len(requested) > 0 {
		active, activeWarns := resolveActiveAgents(requested, toAgent)
		return override, active, append(warns, activeWarns...), nil
	}
	if cur, _ := d.Board.GetCoordinator(); cur != nil && len(cur.ActiveAgents) > 0 {
		if missing := missingExecutableAgents(cur.ActiveAgents, toAgent); len(missing) > 0 {
			warns = append(warns, fmt.Sprintf("active_agents에 실행 가능한 에이전트가 빠졌습니다: %s", strings.Join(missing, ", ")))
		}
		return override, nil, warns, nil
	}
	return override, agents.ExecutableIDs(), warns, nil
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
