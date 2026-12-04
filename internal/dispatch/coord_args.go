package dispatch

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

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
		switch action {
		case "handoff", "status", "set_deputy", "set_succession", "check_absence":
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
