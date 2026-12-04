package dispatch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/notify"
)

type captureNotifier struct {
	mu     sync.Mutex
	events []notify.Event
}

func (c *captureNotifier) Notify(_ context.Context, ev notify.Event) error {
	c.mu.Lock()
	c.events = append(c.events, ev)
	c.mu.Unlock()
	return nil
}

func (c *captureNotifier) list() []notify.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]notify.Event(nil), c.events...)
}

func TestCoordinatorAbsence180sRevokesAnnouncesAndSucceedsDeputy(t *testing.T) {
	d, userCtx := setupCoordTestEnv(t, `[
		{"id":"claude","availability":"available","coordinator_capable":true},
		{"id":"agy","availability":"available","coordinator_capable":true},
		{"id":"codex","availability":"available","coordinator_capable":true}
	]`)

	// 운영자 지정으로 claude 취임 + 부지휘자 agy + 승인 목록 [codex, agy]
	l1Any, err := d.CallTool(userCtx, "a2a_coordinator_lease", map[string]any{
		"action": "assign", "to_agent": "claude", "reason": "지휘자는 claude",
	})
	if err != nil {
		t.Fatal(err)
	}
	l1 := l1Any.(board.CoordinatorLease)
	if _, err := d.CallTool(userCtx, "a2a_coordinator_lease", map[string]any{
		"action": "set_deputy", "to_agent": "agy", "reason": "사용자 임명 부지휘자",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CallTool(userCtx, "a2a_coordinator_lease", map[string]any{
		"action": "set_succession", "succession": []any{"codex", "agy"},
	}); err != nil {
		t.Fatal(err)
	}

	// 180초 전에는 박탈되지 않음
	before := unixSecondsTime(l1.LastHeartbeat).Add(179 * time.Second)
	res, err := d.CheckCoordinatorAbsence(before)
	if err != nil || res.Revoked {
		t.Fatalf("179초 시점에 박탈되면 안 됨: %+v, err=%v", res, err)
	}

	// 180초 경과: 박탈(revoked: absent) + 지정 부지휘자 agy 자동 승계 + 전체 에이전트 및 user 공지
	after := unixSecondsTime(l1.LastHeartbeat).Add(181 * time.Second)
	res, err = d.CheckCoordinatorAbsence(after)
	if err != nil || !res.Revoked || !res.Succeeded || res.SuccessionSource != "deputy" || res.NewLease.Leader != "agy" || res.NewLease.Term != 2 {
		t.Fatalf("180초 부재 자동 승계 불일치: %+v, err=%v", res, err)
	}
	for _, recipient := range []string{"agy", "codex", "claude", agents.User} {
		inbox, err := d.Board.ReceiveInbox(recipient, false, false, 20, false)
		if err != nil {
			t.Fatalf("inbox(%s) 실패: %v", recipient, err)
		}
		found := false
		for _, msg := range inbox.Messages {
			if msg.Intent == "sync" && strings.Contains(msg.Content, "revoked: absent") && strings.Contains(msg.Content, "agy") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s 수신함에 박탈·승계 공지가 없음: %+v", recipient, inbox.Messages)
		}
	}
}

func TestCoordinatorSuccessionFallbackCooldownAndHeartbeatAvailability(t *testing.T) {
	staleTS := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)
	d, userCtx := setupCoordTestEnv(t, `[
		{"id":"claude","availability":"available","coordinator_capable":true},
		{"id":"agy","availability":"available","coordinator_capable":true},
		{"id":"codex","availability":"available","availability_updated_at":"`+staleTS+`","coordinator_capable":true},
		{"id":"hermes","availability":"available","coordinator_capable":false}
	]`)

	l1Any, err := d.CallTool(userCtx, "a2a_coordinator_lease", map[string]any{
		"action": "assign", "to_agent": "claude", "reason": "초기 지정",
	})
	if err != nil {
		t.Fatal(err)
	}
	l1 := l1Any.(board.CoordinatorLease)
	if _, err := d.CallTool(userCtx, "a2a_coordinator_lease", map[string]any{
		"action": "set_deputy", "to_agent": "agy",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CallTool(userCtx, "a2a_coordinator_lease", map[string]any{
		"action": "set_succession", "succession": []any{"hermes", "codex"},
	}); err != nil {
		t.Fatal(err)
	}

	// agy 는 쿨다운 중, hermes 는 coordinator_capable=false, codex 는 24시간 넘은 수동 값(unknown) -> 모두 부적격
	if err := d.Board.SetCooldown("agy", float64(time.Now().Add(30*time.Minute).Unix())); err != nil {
		t.Fatal(err)
	}
	// codex 가 heartbeat 로 자신의 availability=available 을 갱신하면 승계 자격을 회복한다(#105 보강)
	if _, err := d.CallTool(context.Background(), "a2a_coordinator_lease", map[string]any{
		"action": "heartbeat", "agent_id": "codex", "availability": "available", "status_reason": "정상",
	}); err != nil {
		t.Fatalf("heartbeat 실패: %v", err)
	}

	after := unixSecondsTime(l1.LastHeartbeat).Add(181 * time.Second)
	res, err := d.CheckCoordinatorAbsence(after)
	if err != nil || !res.Revoked || !res.Succeeded || res.SuccessionSource != "approved_succession" || res.NewLease.Leader != "codex" {
		t.Fatalf("부지휘자 쿨다운·hermes 비적격 후 codex 승계 기대: %+v, err=%v", res, err)
	}
}

func TestCoordinatorAbsenceVacantNotifiesUserAndBlocksFormerLeaderReclaim(t *testing.T) {
	d, userCtx := setupCoordTestEnv(t, `[
		{"id":"claude","availability":"available","coordinator_capable":true},
		{"id":"agy","availability":"limited","coordinator_capable":true},
		{"id":"codex","availability":"available","coordinator_capable":false}
	]`)
	jobsPath := os.Getenv("A2A_JOBS_FILE")
	if err := os.WriteFile(jobsPath, []byte(`{"coordinator_absent_after":"180s","notify":{"enabled":true,"states":["input-required"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	capNotify := &captureNotifier{}
	d.Notifier = capNotify

	l1Any, err := d.CallTool(userCtx, "a2a_coordinator_lease", map[string]any{
		"action": "assign", "to_agent": "claude", "reason": "초기 지정",
	})
	if err != nil {
		t.Fatal(err)
	}
	l1 := l1Any.(board.CoordinatorLease)
	if _, err := d.CallTool(userCtx, "a2a_coordinator_lease", map[string]any{
		"action": "set_deputy", "to_agent": "agy",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CallTool(userCtx, "a2a_coordinator_lease", map[string]any{
		"action": "set_succession", "succession": []any{"codex"},
	}); err != nil {
		t.Fatal(err)
	}

	// agy=limited, codex=coordinator_capable:false -> 적격 후보 없음 -> 공석 + user 공지 + notify
	after := unixSecondsTime(l1.LastHeartbeat).Add(181 * time.Second)
	res, err := d.CheckCoordinatorAbsence(after)
	if err != nil || !res.Revoked || res.Succeeded || res.RevokedLease.Revoked != "absent" {
		t.Fatalf("공석 판정 실패: %+v, err=%v", res, err)
	}
	d.Wait()
	events := capNotify.list()
	if len(events) != 1 || events[0].State != notify.StateInputRequired || !strings.Contains(events[0].Summary, "공석") {
		t.Fatalf("공석 외부 알림 누락: %+v", events)
	}

	// 복귀한 전임 지휘자 claude 는 renew/claim 으로 자동 복귀 불가(#105 규칙 3)
	if _, err := d.CallTool(context.Background(), "a2a_coordinator_lease", map[string]any{
		"action": "renew", "agent_id": "claude", "expected_term": float64(1),
	}); !errors.Is(err, board.ErrLeaseRevoked) {
		t.Fatalf("박탈된 전임 지휘자 renew 는 ErrLeaseRevoked 여야 함: %v", err)
	}
	if _, err := d.CallTool(context.Background(), "a2a_coordinator_lease", map[string]any{
		"action": "claim", "agent_id": "claude", "expected_term": float64(1),
	}); !errors.Is(err, board.ErrRevokedLeaderCannotReclaim) {
		t.Fatalf("박탈된 전임 지휘자 claim 은 ErrRevokedLeaderCannotReclaim 이어야 함: %v", err)
	}

	// 운영자 직접 지정으로만 복귀 가능
	reassigned, err := d.CallTool(userCtx, "a2a_coordinator_lease", map[string]any{
		"action": "assign", "to_agent": "claude", "reason": "복귀 확인 후 재지정",
	})
	if err != nil || reassigned.(board.CoordinatorLease).Leader != "claude" || reassigned.(board.CoordinatorLease).Term != 2 {
		t.Fatalf("운영자 재지정 실패: %+v, err=%v", reassigned, err)
	}
}

func TestJobsConfigCoordinatorAbsentAfterValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.json")
	t.Setenv("A2A_JOBS_FILE", path)
	if err := os.WriteFile(path, []byte(`{"coordinator_absent_after":"-5s"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadJobsConfig(); err == nil {
		t.Fatal("음수 coordinator_absent_after 는 거절돼야 함")
	}
	if err := os.WriteFile(path, []byte(`{"coordinator_absent_after":"2m"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadJobsConfig()
	if err != nil {
		t.Fatalf("유효한 coordinator_absent_after 파싱 실패: %v", err)
	}
	got, err := cfg.coordinatorAbsentAfter()
	if err != nil || got != 2*time.Minute {
		t.Fatalf("coordinatorAbsentAfter = %v, %v; want 2m", got, err)
	}
}
