package dispatch

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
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

func (d *Dispatcher) callCoordinatorLease(args map[string]any) (any, error) {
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
	case "claim":
		return d.claimCoordinatorLease(agentID, ttl, args)
	case "renew":
		return d.renewCoordinatorLease(agentID, ttl, args)
	case "handoff":
		return d.handoffCoordinatorLease(agentID, ttl, args)
	default:
		return nil, fmt.Errorf("a2a_coordinator_lease: 알 수 없는 action %q (status|claim|renew|handoff)", action)
	}
}

func (d *Dispatcher) statusCoordinatorLease() (any, error) {
	now := time.Now()
	d.checkCoordinatorExpiry(now)
	lease, err := d.Board.GetCoordinator()
	if err != nil {
		return nil, err
	}
	resp := map[string]any{
		"coordinator": lease,
		"status":      board.CoordinatorStatus(lease, now),
		"source":      "coord.json",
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
	activeAgents, warns := resolveActiveAgents(strSliceArg(args, "active_agents"), agentID)
	if override {
		warns = append(warns, fmt.Sprintf("coordinator_capable=false 대상 %q 에 force 우회로 지휘권을 부여했습니다 (사유: %s)", agentID, strings.TrimSpace(reason)))
	}
	lease, err := d.Board.ClaimCoordinatorWithOptions(board.CoordinatorClaimOptions{
		AgentID:         agentID,
		ExpectedTerm:    expectedTerm,
		TTL:             ttl,
		Reason:          reason,
		ActiveAgents:    activeAgents,
		Force:           force,
		CapableOverride: override,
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
	lease, err := d.Board.RenewCoordinator(agentID, expectedTerm, ttl)
	if errors.Is(err, board.ErrLeaseExpired) {
		d.checkCoordinatorExpiry(time.Now())
	}
	return lease, err
}

func (d *Dispatcher) handoffCoordinatorLease(agentID string, ttl time.Duration, args map[string]any) (any, error) {
	if err := requireAgentID("handoff", agentID); err != nil {
		return nil, err
	}
	expectedTerm, err := parseExpectedTerm(args)
	if err != nil {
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

func requireAgentID(action, agentID string) error {
	if agentID != "" && agentID != agents.User {
		return nil
	}
	return fmt.Errorf("a2a_coordinator_lease %s: -agent 또는 A2A_AGENT_ID 필요: %w", action, ErrAgentIDRequired)
}

func parseExpectedTerm(args map[string]any) (uint64, error) {
	raw, ok := args["expected_term"]
	if !ok || raw == nil {
		return 0, fmt.Errorf("a2a_coordinator_lease: expected_term 인자가 필요합니다")
	}
	switch n := raw.(type) {
	case uint64:
		return n, nil
	case int:
		if n < 0 {
			return 0, fmt.Errorf("a2a_coordinator_lease: expected_term 은 음이 아닌 정수여야 합니다: %d", n)
		}
		return uint64(n), nil
	case int64:
		if n < 0 {
			return 0, fmt.Errorf("a2a_coordinator_lease: expected_term 은 음이 아닌 정수여야 합니다: %d", n)
		}
		return uint64(n), nil
	case json.Number:
		v, err := strconv.ParseUint(strings.TrimSpace(n.String()), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("a2a_coordinator_lease: expected_term 은 uint64 정수여야 합니다: %q", n.String())
		}
		return v, nil
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || math.Trunc(n) != n || n > maxExactFloat53 {
			return 0, fmt.Errorf("a2a_coordinator_lease: expected_term 은 정밀도 손실 없는 음이 아닌 정수여야 합니다: %v", n)
		}
		return uint64(n), nil
	default:
		return 0, fmt.Errorf("a2a_coordinator_lease: expected_term 형식이 잘못되었습니다(%T)", raw)
	}
}

func parseLeaseTTL(args map[string]any, action string) (time.Duration, error) {
	raw, ok := args["ttl_seconds"]
	if !ok || raw == nil {
		return board.DefaultLeaseTTL, nil
	}
	var sec int64
	switch n := raw.(type) {
	case int:
		sec = int64(n)
	case int64:
		sec = n
	case uint64:
		if n > uint64(maxLeaseTTLSeconds) {
			return 0, fmt.Errorf("a2a_coordinator_lease: ttl_seconds 범위 초과(최대 %d초): %d", maxLeaseTTLSeconds, n)
		}
		sec = int64(n)
	case json.Number:
		v, err := strconv.ParseInt(strings.TrimSpace(n.String()), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("a2a_coordinator_lease: ttl_seconds 는 정수여야 합니다: %q", n.String())
		}
		sec = v
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n || n < 0 || n > float64(maxLeaseTTLSeconds) {
			return 0, fmt.Errorf("a2a_coordinator_lease: ttl_seconds 는 범위(0..=%d) 내 정수여야 합니다: %v", maxLeaseTTLSeconds, n)
		}
		sec = int64(n)
	default:
		return 0, fmt.Errorf("a2a_coordinator_lease: ttl_seconds 형식이 잘못되었습니다(%T)", raw)
	}
	if sec < 0 || sec > maxLeaseTTLSeconds {
		return 0, fmt.Errorf("a2a_coordinator_lease: ttl_seconds 는 0..=%d 범위여야 합니다: %d", maxLeaseTTLSeconds, sec)
	}
	if sec == 0 {
		if action == "handoff" {
			return board.DefaultLeaseTTL, nil
		}
		return 0, fmt.Errorf("a2a_coordinator_lease: ttl_seconds 는 양의 정수여야 합니다: %d", sec)
	}
	return time.Duration(sec) * time.Second, nil
}

func strSliceArg(m map[string]any, k string) []string {
	v, ok := m[k]
	if !ok {
		return nil
	}
	switch s := v.(type) {
	case []string:
		return s
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			if str, ok := item.(string); ok && strings.TrimSpace(str) != "" {
				out = append(out, strings.TrimSpace(str))
			}
		}
		return out
	case string:
		var out []string
		for _, part := range strings.Split(s, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	default:
		return nil
	}
}
