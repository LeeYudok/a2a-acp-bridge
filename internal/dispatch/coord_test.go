package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

func writeCoordTestAgents(t *testing.T, payload string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agents.json")
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatalf("agents.json 쓰기 실패: %v", err)
	}
	t.Setenv("A2A_AGENTS_FILE", path)
}

func setupCoordTestEnv(t *testing.T, agentsJSON string) (*Dispatcher, context.Context) {
	t.Helper()
	dir := t.TempDir()
	agentsPath := filepath.Join(dir, "agents.json")
	if err := os.WriteFile(agentsPath, []byte(agentsJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_AGENTS_FILE", agentsPath)
	t.Setenv("A2A_JOBS_FILE", filepath.Join(dir, "jobs.json"))
	b := board.New(filepath.Join(dir, "board.json"))
	d := &Dispatcher{Board: b, Caller: "agy", DefaultCwd: dir}
	return d, WithPrivilegedActor(context.Background(), agents.User)
}

func TestCoordinatorLeaseMCPDispatch(t *testing.T) {
	d, userCtx := setupCoordTestEnv(t, `[
		{"id":"agy","availability":"available","coordinator_capable":true},
		{"id":"codex","availability":"available","coordinator_capable":true},
		{"id":"claude","availability":"available","coordinator_capable":true},
		{"id":"hermes","availability":"available","coordinator_capable":true}
	]`)
	ctx := context.Background()

	// 초기 상태: coordinator 없음
	res, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{"action": "status"})
	if err != nil {
		t.Fatalf("status 실패: %v", err)
	}
	if statusMap, ok := res.(map[string]any); !ok || statusMap["coordinator"].(*board.CoordinatorLease) != nil || statusMap["status"] != "vacant" {
		t.Fatalf("초기 coordinator 는 nil 이어야 합니다: %#v", res)
	}

	// 승계 목록 없이 비지휘자 claim 은 거절돼야 함(#105 규칙 1)
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action":        "claim",
		"expected_term": float64(0),
	}); !errors.Is(err, board.ErrSuccessionDenied) {
		t.Fatalf("승인 없는 claim 은 ErrSuccessionDenied 여야 합니다: %v", err)
	}

	// 운영자 직접 지정으로 term 1 취임(#105 규칙 2)
	assigned, err := d.CallTool(userCtx, "a2a_coordinator_lease", map[string]any{
		"action":        "assign",
		"to_agent":      "agy",
		"ttl_seconds":   float64(1200),
		"reason":        "초기 지휘",
		"active_agents": []any{"agy", "codex", "claude", "hermes"},
	})
	if err != nil {
		t.Fatalf("assign 실패: %v", err)
	}
	lease := assigned.(board.CoordinatorLease)
	if lease.Term != 1 || lease.Leader != "agy" || lease.AssignedBy != "user" {
		t.Fatalf("assign 결과 불일치: %+v", lease)
	}

	active, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{"action": "status"})
	if err != nil || active.(map[string]any)["status"] != "active" {
		t.Fatalf("assign 뒤 status 는 active 여야 합니다: %#v, err=%v", active, err)
	}

	// discover 결과에도 coordinator 리스가 노출돼야 함
	discAny, err := d.CallTool(ctx, "a2a_discover_agents", map[string]any{})
	if err != nil {
		t.Fatalf("discover 실패: %v", err)
	}
	disc := discAny.(agents.Discovery)
	if disc.Coordinator == nil || disc.Coordinator.Leader != "agy" || disc.Coordinator.Term != 1 {
		t.Fatalf("Discovery.Coordinator 미노출: %+v", disc.Coordinator)
	}

	// 비지휘자 force 페일오버는 거절돼야 함(#105 규칙 1)
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action":        "claim",
		"agent_id":      "hermes",
		"expected_term": float64(1),
		"reason":        "강제 탈취 시도",
		"force":         true,
	}); !errors.Is(err, board.ErrForceForbidden) {
		t.Fatalf("비지휘자 force claim 은 ErrForceForbidden 이어야 합니다: %v", err)
	}

	// 현 지휘자의 handoff 로 hermes 에게 권한 부여(term 2)
	handed, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action":        "handoff",
		"agent_id":      "agy",
		"to_agent":      "hermes",
		"expected_term": float64(1),
		"reason":        "정상 권한 부여",
	})
	if err != nil {
		t.Fatalf("handoff 실패: %v", err)
	}
	lease2 := handed.(board.CoordinatorLease)
	if lease2.Term != 2 || lease2.Leader != "hermes" || lease2.AssignedBy != "handoff" {
		t.Fatalf("handoff 불일치: %+v", lease2)
	}

	// 잘못된 action 은 오류 반환
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{"action": "bogus"}); err == nil {
		t.Fatal("잘못된 action 은 오류여야 합니다")
	}

	// expected_term 누락·소수·잘못된 타입 거부
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{"action": "renew", "agent_id": "hermes"}); err == nil {
		t.Fatal("expected_term 누락 renew 는 오류여야 합니다")
	}
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{"action": "renew", "agent_id": "hermes", "expected_term": float64(1.9)}); err == nil {
		t.Fatal("소수 expected_term(1.9) 은 거부돼야 합니다")
	}
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{"action": "claim", "agent_id": "codex", "expected_term": "2"}); err == nil {
		t.Fatal("문자열 expected_term 은 거부돼야 합니다")
	}

	// renew expected_term CAS 검증
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{"action": "renew", "agent_id": "hermes", "expected_term": float64(1)}); !errors.Is(err, board.ErrTermMismatch) {
		t.Fatalf("구버전 expected_term renew 는 ErrTermMismatch 여야 합니다: %v", err)
	}
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{"action": "renew", "agent_id": "hermes", "expected_term": float64(2), "ttl_seconds": float64(900)}); err != nil {
		t.Fatalf("정상 expected_term renew 실패: %v", err)
	}

	// json.Number·float64 정밀도·TTL 범위 검증
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action": "claim", "agent_id": "codex", "expected_term": json.Number("18446744073709551615"),
	}); !errors.Is(err, board.ErrTermMismatch) {
		t.Fatalf("json.Number MaxUint64 는 정밀 파싱되어 ErrTermMismatch 여야 합니다: %v", err)
	}
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action": "claim", "agent_id": "codex", "expected_term": float64(uint64(1)<<53 + 2),
	}); err == nil {
		t.Fatal("2^53 초과 float64 expected_term 은 정밀도 손실로 거부돼야 합니다")
	}
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action": "claim", "agent_id": "codex", "expected_term": float64(2), "ttl_seconds": uint64(math.MaxUint64),
	}); err == nil {
		t.Fatal("MaxUint64 ttl_seconds 는 거부돼야 합니다")
	}
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action": "claim", "agent_id": "codex", "expected_term": float64(2), "ttl_seconds": json.Number("9223372037"),
	}); err == nil {
		t.Fatal("Duration 최댓값 초과 ttl_seconds 는 거부돼야 합니다")
	}
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action": "claim", "agent_id": "codex", "expected_term": float64(2), "ttl_seconds": 0,
	}); err == nil {
		t.Fatal("claim 의 ttl_seconds=0 은 거부돼야 합니다")
	}
	if _, err := parseLeaseTTL(map[string]any{"ttl_seconds": int64(300)}, "renew"); err != nil {
		t.Fatalf("정상 ttl_seconds 파싱 실패: %v", err)
	}
	_ = time.Second
}

func TestCoordinatorAnonymousCallerCannotMutateLease(t *testing.T) {
	d, userCtx := setupCoordTestEnv(t, `[{"id":"codex","availability":"available","coordinator_capable":true}]`)
	d.Caller = ""
	ctx := context.Background()

	status, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{"action": "status"})
	if err != nil {
		t.Fatalf("익명 status 는 허용돼야 합니다: %v", err)
	}
	if status.(map[string]any)["status"] != "vacant" {
		t.Fatalf("익명 status 결과 불일치: %#v", status)
	}

	actions := []map[string]any{
		{"action": "claim", "expected_term": float64(0)},
		{"action": "renew", "expected_term": float64(0)},
		{"action": "handoff", "expected_term": float64(0)},
		{"action": "claim", "agent_id": agents.User, "expected_term": float64(0)},
	}
	for _, args := range actions {
		if _, err := d.CallTool(ctx, "a2a_coordinator_lease", args); !errors.Is(err, ErrAgentIDRequired) {
			t.Errorf("익명 %s 호출은 ErrAgentIDRequired 여야 합니다: %v", args["action"], err)
		}
	}

	if _, err := d.CallTool(userCtx, "a2a_coordinator_lease", map[string]any{
		"action": "set_succession", "succession": []any{"codex"},
	}); err != nil {
		t.Fatalf("운영자 승인 목록 등록 실패: %v", err)
	}
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action": "claim", "agent_id": "codex", "expected_term": float64(0),
	}); err != nil {
		t.Fatalf("승인된 후보가 명시 agent_id 로 claim 할 수 있어야 합니다: %v", err)
	}
}
