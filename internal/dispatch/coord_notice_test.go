package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/acp/acptest"
	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/notify"
)

const issue103AgentsJSON = `[
	{"id":"agy","availability":"available","coordinator_capable":true,"executor":{"type":"acp","command":["agy","acp"]}},
	{"id":"codex","availability":"available","coordinator_capable":true,"executor":{"type":"codex","command":["codex"]}},
	{"id":"claude","availability":"available","coordinator_capable":false,"executor":{"type":"claude","command":["claude"]}},
	{"id":"hermes","availability":"available","coordinator_capable":false,"executor":{"type":"acp","command":["hermes","acp"]}},
	{"id":"pi","availability":"available","coordinator_capable":false,"executor":{"type":"pi","command":["pi"]}},
	{"id":"observer","availability":"available","coordinator_capable":false}
]`

// seedSuccession 은 공석에서 claim 이 가능하도록 운영자 승인 승계 목록을 등록한다(#105).
func seedSuccession(t *testing.T, d *Dispatcher, ids ...string) {
	t.Helper()
	list := make([]any, 0, len(ids))
	for _, id := range ids {
		list = append(list, id)
	}
	userCtx := WithPrivilegedActor(context.Background(), agents.User)
	if _, err := d.CallTool(userCtx, "a2a_coordinator_lease", map[string]any{
		"action": "set_succession", "succession": list,
	}); err != nil {
		t.Fatalf("승인 승계 목록 등록 실패: %v", err)
	}
}

func TestDelegationPromptIncludesCoordinatorInfo(t *testing.T) {
	writeCoordTestAgents(t, issue103AgentsJSON)
	writeJobsConfig(t, `{"prompt_contract":"off","require_evidence":false}`)

	prompts := filepath.Join(t.TempDir(), "prompts.log")
	acptest.LogPrompts(t, prompts)
	d := newTestDispatcher(t, newMockPool(t))
	d.Caller = "codex"
	seedSuccession(t, d, "codex")
	ctx := context.Background()

	// 1. vacant 상태 위임 프롬프트
	if _, err := d.CallTool(ctx, "acp_delegate_to_agy", map[string]any{
		"prompt": "지휘자 없을 때 확인", "until_done": false,
	}); err != nil {
		t.Fatalf("vacant 위임 실패: %v", err)
	}
	raw, err := os.ReadFile(prompts)
	if err != nil {
		t.Fatalf("프롬프트 로그 읽기 실패: %v", err)
	}
	if !strings.Contains(string(raw), "현재 지휘자: 없음 (vacant), 결과 보고 대상: codex") {
		t.Fatalf("vacant 지휘 정보 누락:\n%s", raw)
	}

	// 2. active 상태 위임 프롬프트
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action": "claim", "agent_id": "codex", "expected_term": float64(0), "ttl_seconds": float64(1800), "reason": "지휘 시작",
	}); err != nil {
		t.Fatalf("claim 실패: %v", err)
	}
	if err := os.WriteFile(prompts, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CallTool(ctx, "acp_delegate_to_agy", map[string]any{
		"prompt": "지휘자 있을 때 확인", "from_agent": "claude", "until_done": true,
	}); err != nil {
		t.Fatalf("active 위임 실패: %v", err)
	}
	raw, err = os.ReadFile(prompts)
	if err != nil {
		t.Fatalf("프롬프트 로그 읽기 실패: %v", err)
	}
	got := string(raw)
	for _, want := range []string{"지휘 정보(#103):", "현재 지휘자: codex (term 1, 기한 ", "), 결과 보고 대상: claude", "dok3orchestrator coord status"} {
		if !strings.Contains(got, want) {
			t.Errorf("위임 프롬프트에 %q 없음:\n%s", want, got)
		}
	}
}

func TestCoordinatorChangeBroadcastsSyncAndNotifies(t *testing.T) {
	fastNotifyRetry(t)
	writeCoordTestAgents(t, issue103AgentsJSON)
	writeJobsConfig(t, `{"prompt_contract":"off","require_evidence":false,"notify":{"enabled":true,"states":["coordinator"]}}`)

	rec := &recordingNotifier{}
	d := newTestDispatcher(t, nil)
	d.Notifier = rec
	seedSuccession(t, d, "codex")
	ctx := context.Background()

	// claim -> 모든 등록 에이전트 수신함에 sync 공지 + #93 알림
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action": "claim", "agent_id": "codex", "expected_term": float64(0), "reason": "초기 지휘",
	}); err != nil {
		t.Fatalf("claim 실패: %v", err)
	}
	d.Wait()
	for _, id := range []string{"agy", "codex", "claude", "hermes", "pi", "observer"} {
		msgs, err := d.Board.ReceiveMessages(id, true, true, 10)
		if err != nil || len(msgs) != 1 {
			t.Fatalf("claim 뒤 %s 수신함 = %d건 (err=%v), 원하는 값 1건", id, len(msgs), err)
		}
		if msgs[0].Intent != "sync" || !strings.Contains(msgs[0].Content, "현재 지휘자: codex (term 1") {
			t.Fatalf("claim 공지 내용 불일치(%s): %+v", id, msgs[0])
		}
	}
	// sync 공지는 보드 태스크를 오염시키지 않아야 한다
	if tasks, err := d.Board.ListTasks(20); err != nil || len(tasks) != 0 {
		t.Fatalf("sync 공지가 태스크를 생성함: tasks=%+v, err=%v", tasks, err)
	}

	// handoff -> agy·hermes·pi·codex·claude 모두 수신함에 자동 공지
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action": "handoff", "agent_id": "codex", "to_agent": "agy", "expected_term": float64(1), "reason": "교대",
	}); err != nil {
		t.Fatalf("handoff 실패: %v", err)
	}
	d.Wait()
	for _, id := range []string{"agy", "hermes", "pi", "codex", "claude"} {
		msgs, err := d.Board.ReceiveMessages(id, true, true, 10)
		if err != nil || len(msgs) != 1 {
			t.Fatalf("handoff 뒤 %s 수신함 = %d건 (err=%v), 원하는 값 1건", id, len(msgs), err)
		}
		if msgs[0].Intent != "sync" || !strings.Contains(msgs[0].Content, "현재 지휘자: agy (term 2") {
			t.Fatalf("handoff 공지 내용 불일치(%s): %+v", id, msgs[0])
		}
	}

	// 만료 공지: TTL 만료 후 RecoverJobs/status 에서 1회만 브로드캐스트
	shortLease, err := d.Board.HandoffCoordinator("agy", "codex", 2, "단기", 15*time.Millisecond)
	if err != nil {
		t.Fatalf("단기 handoff 실패: %v", err)
	}
	for board.CoordinatorStatus(&shortLease, time.Now()) != "expired" {
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := d.RecoverJobs(); err != nil {
		t.Fatalf("RecoverJobs 실패: %v", err)
	}
	// 두 번째 호출(status)은 중복 공지하지 않아야 한다
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{"action": "status"}); err != nil {
		t.Fatalf("status 실패: %v", err)
	}
	d.Wait()
	for _, id := range []string{"agy", "hermes", "pi", "codex"} {
		msgs, err := d.Board.ReceiveMessages(id, true, true, 10)
		if err != nil || len(msgs) != 1 {
			t.Fatalf("만료 뒤 %s 수신함 = %d건 (err=%v), 원하는 값 1건(중복 금지)", id, len(msgs), err)
		}
		if msgs[0].Intent != "sync" || !strings.Contains(msgs[0].Content, "[지휘권 만료]") || !strings.Contains(msgs[0].Content, "term 3") {
			t.Fatalf("만료 공지 내용 불일치(%s): %+v", id, msgs[0])
		}
	}

	evs := rec.snapshot()
	if len(evs) != 3 {
		t.Fatalf("notify 이벤트 수 = %d, 원하는 값 3 (claim·handoff·expired): %+v", len(evs), evs)
	}
	for i, ev := range evs {
		if ev.State != notify.StateCoordinator {
			t.Errorf("evs[%d].State = %q, 원하는 값 %q", i, ev.State, notify.StateCoordinator)
		}
	}
}

func TestCoordinatorActiveAgentsDefaultAndMissingWarning(t *testing.T) {
	writeCoordTestAgents(t, issue103AgentsJSON)
	d := newTestDispatcher(t, nil)
	seedSuccession(t, d, "codex")
	ctx := context.Background()

	// active_agents 비우면 실행 가능한 카드 전체로 자동 채움(observer 제외)
	res, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action": "claim", "agent_id": "codex", "expected_term": float64(0),
	})
	if err != nil {
		t.Fatalf("claim 실패: %v", err)
	}
	lease := res.(board.CoordinatorLease)
	wantExec := []string{"agy", "codex", "claude", "hermes", "pi"}
	if !slices.Equal(lease.ActiveAgents, wantExec) {
		t.Fatalf("기본 active_agents = %v, 원하는 값 %v", lease.ActiveAgents, wantExec)
	}
	if len(lease.Warnings) != 0 {
		t.Fatalf("전체 실행 가능 카드가 포함됐는데 경고 발생: %v", lease.Warnings)
	}

	// 일부만 지정하면 빠진 실행 가능 에이전트를 경고(claim·status 모두)
	res2, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action": "claim", "agent_id": "codex", "expected_term": float64(1),
		"active_agents": []any{"codex", "claude"},
	})
	if err != nil {
		t.Fatalf("부분 active_agents claim 실패: %v", err)
	}
	lease2 := res2.(board.CoordinatorLease)
	if len(lease2.Warnings) == 0 || !strings.Contains(lease2.Warnings[0], "agy") || !strings.Contains(lease2.Warnings[0], "hermes") || !strings.Contains(lease2.Warnings[0], "pi") {
		t.Fatalf("누락 경고 불일치: %v", lease2.Warnings)
	}
	// Warnings 는 coord.json 에 영속 저장되지 않아야 한다
	persisted, err := d.Board.GetCoordinator()
	if err != nil || persisted == nil || len(persisted.Warnings) != 0 {
		t.Fatalf("coord.json 에 transient Warnings 가 저장됨: %+v", persisted)
	}
	statusAny, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{"action": "status"})
	if err != nil {
		t.Fatalf("status 실패: %v", err)
	}
	statusMap := statusAny.(map[string]any)
	if statusMap["source"] != "coord.json" {
		t.Fatalf("status source = %v, 원하는 값 coord.json", statusMap["source"])
	}
	if warns, ok := statusMap["warnings"].([]string); !ok || len(warns) == 0 || !strings.Contains(warns[0], "pi") {
		t.Fatalf("status warnings 누락: %#v", statusMap["warnings"])
	}
}

func TestCoordinatorCapableEnforcementAndForceOverride(t *testing.T) {
	writeCoordTestAgents(t, issue103AgentsJSON)
	d := newTestDispatcher(t, nil)
	seedSuccession(t, d, "codex")
	ctx := context.Background()

	// coordinator_capable=false 카드의 claim 거절
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action": "claim", "agent_id": "claude", "expected_term": float64(0),
	}); !errors.Is(err, ErrNotCoordinatorCapable) {
		t.Fatalf("claude claim = %v, 원하는 값 ErrNotCoordinatorCapable", err)
	}
	// force=true 여도 reason 없으면 거절
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action": "claim", "agent_id": "claude", "expected_term": float64(0), "force": true, "reason": "  ",
	}); !errors.Is(err, board.ErrReasonRequired) {
		t.Fatalf("reason 없는 force claim = %v, 원하는 값 ErrReasonRequired", err)
	}

	// codex(capable=true)가 먼저 선점한 뒤 claude(capable=false)로 handoff 시도
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action": "claim", "agent_id": "codex", "expected_term": float64(0),
	}); err != nil {
		t.Fatalf("codex claim 실패: %v", err)
	}
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action": "handoff", "agent_id": "codex", "to_agent": "claude", "expected_term": float64(1), "reason": "일반 이양",
	}); !errors.Is(err, ErrNotCoordinatorCapable) {
		t.Fatalf("claude handoff(force 없음) = %v, 원하는 값 ErrNotCoordinatorCapable", err)
	}
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action": "handoff", "agent_id": "codex", "to_agent": "claude", "expected_term": float64(1), "force": true,
	}); !errors.Is(err, board.ErrReasonRequired) {
		t.Fatalf("reason 없는 force handoff = %v, 원하는 값 ErrReasonRequired", err)
	}

	// 운영자 명시(force + reason)일 때만 허용하고 coord.json 과 공지에 기록
	res, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action": "handoff", "agent_id": "codex", "to_agent": "claude", "expected_term": float64(1),
		"force": true, "reason": "운영자 명시 지시",
	})
	if err != nil {
		t.Fatalf("force+reason handoff 실패: %v", err)
	}
	lease := res.(board.CoordinatorLease)
	if !lease.CapableOverride || lease.Leader != "claude" || lease.Term != 2 {
		t.Fatalf("override 기록 누락: %+v", lease)
	}
	if len(lease.Warnings) == 0 || !strings.Contains(lease.Warnings[0], "coordinator_capable=false") {
		t.Fatalf("override 경고 누락: %v", lease.Warnings)
	}
	stored, err := d.Board.GetCoordinator()
	if err != nil || stored == nil || !stored.CapableOverride {
		t.Fatalf("coord.json 에 CapableOverride 가 저장되지 않음: %+v", stored)
	}
	msgs, err := d.Board.ReceiveMessages("pi", true, true, 10)
	if err != nil || len(msgs) == 0 || !strings.Contains(msgs[len(msgs)-1].Content, "coordinator_capable=false force 우회") {
		t.Fatalf("우회 공지 누락: %+v, err=%v", msgs, err)
	}
}

func TestDiscoverShowsCoordinatorAtTopOfJSON(t *testing.T) {
	writeCoordTestAgents(t, issue103AgentsJSON)
	d := newTestDispatcher(t, nil)
	seedSuccession(t, d, "codex")
	ctx := context.Background()

	// vacant 에서도 맨 위가 coordinator_status
	rawVacant, err := d.CallTool(ctx, "a2a_discover_agents", map[string]any{})
	if err != nil {
		t.Fatalf("discover(vacant) 실패: %v", err)
	}
	discVacant := rawVacant.(agents.Discovery)
	if discVacant.CoordinatorStatus != "vacant" {
		t.Fatalf("CoordinatorStatus = %q, 원하는 값 vacant", discVacant.CoordinatorStatus)
	}
	bVacant, err := json.Marshal(discVacant)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(bVacant), `{"coordinator_status":"vacant"`) {
		t.Fatalf("discover(vacant) JSON 맨 위가 coordinator_status 아님: %s", bVacant)
	}

	// active 에서는 맨 위가 coordinator
	if _, err := d.CallTool(ctx, "a2a_coordinator_lease", map[string]any{
		"action": "claim", "agent_id": "codex", "expected_term": float64(0),
	}); err != nil {
		t.Fatalf("claim 실패: %v", err)
	}
	rawActive, err := d.CallTool(ctx, "a2a_discover_agents", map[string]any{})
	if err != nil {
		t.Fatalf("discover(active) 실패: %v", err)
	}
	bActive, err := json.Marshal(rawActive)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(bActive), `{"coordinator":{"leader":"codex"`) {
		t.Fatalf("discover(active) JSON 맨 위가 coordinator 아님: %s", bActive)
	}
}
