package board

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func allEligible(ids ...string) map[string]AgentEligibility {
	m := make(map[string]AgentEligibility, len(ids))
	for _, id := range ids {
		m[id] = AgentEligibility{Registered: true, Available: true, CoordinatorCapable: true}
	}
	return m
}

func TestCoordinatorLeaseRulesGrantAssignAndSuccession(t *testing.T) {
	b := New(filepath.Join(t.TempDir(), "board.json"))

	cur, err := b.GetCoordinator()
	if err != nil || cur != nil {
		t.Fatalf("초기 상태는 nil 이어야 합니다: cur=%v, err=%v", cur, err)
	}

	// 승계 정책 없는 공석 상태에서 비지휘자 claim 은 거절돼야 함(#105 규칙 1)
	if _, err := b.ClaimCoordinator("agy", 0, 30*time.Minute, "무단 선점", nil, false, allEligible("agy"), nil); !errors.Is(err, ErrSuccessionDenied) {
		t.Fatalf("승계 정책 없는 claim 은 ErrSuccessionDenied 여야 합니다: %v", err)
	}

	// 비운영자의 직접 지정(assign)은 거절돼야 함(#105 규칙 2)
	if _, err := b.AssignCoordinator("codex", "codex", "자가 지정", 30*time.Minute, nil); !errors.Is(err, ErrCoordForbidden) {
		t.Fatalf("비운영자 assign 은 ErrCoordForbidden 이어야 합니다: %v", err)
	}

	// 운영자 직접 지정(assign)으로 term 1 즉시 취임
	l1, err := b.AssignCoordinator("user", "agy", "지휘자는 너야", 30*time.Minute, []string{"agy", "codex", "claude"})
	if err != nil {
		t.Fatalf("AssignCoordinator(agy) 실패: %v", err)
	}
	if l1.Term != 1 || l1.Leader != "agy" || l1.AssignedBy != "user" || l1.Reason != "지휘자는 너야" || l1.LastHeartbeat == 0 {
		t.Fatalf("운영자 지정 리스 불일치: %+v", l1)
	}

	// 활성 리스 중 비지휘자의 claim 및 force 는 모두 거절돼야 함(#105 규칙 1)
	if _, err := b.ClaimCoordinator("codex", 1, 30*time.Minute, "무단 탈취", nil, false, allEligible("codex"), []string{"codex"}); !errors.Is(err, ErrLeaseActive) {
		t.Fatalf("활성 리스 중 claim 은 ErrLeaseActive 여야 합니다: %v", err)
	}
	if _, err := b.ClaimCoordinator("codex", 1, 30*time.Minute, "강제 탈취", nil, true, allEligible("codex"), []string{"codex"}); !errors.Is(err, ErrForceForbidden) {
		t.Fatalf("비지휘자 force 는 ErrForceForbidden 이어야 합니다: %v", err)
	}

	// 잘못된 expected_term 은 ErrTermMismatch 반환
	if _, err := b.ClaimCoordinator("codex", 0, 30*time.Minute, "구버전 CAS", nil, false, allEligible("codex"), []string{"codex"}); !errors.Is(err, ErrTermMismatch) {
		t.Fatalf("expectedTerm 불일치는 ErrTermMismatch 여야 합니다: %v", err)
	}

	// 지휘자가 아닌 에이전트의 renew/handoff 차단
	if _, err := b.RenewCoordinator("codex", 1, 10*time.Minute); !errors.Is(err, ErrNotCoordinator) {
		t.Fatalf("비지휘자 Renew 는 ErrNotCoordinator 여야 합니다: %v", err)
	}
	if _, err := b.RenewCoordinator("agy", 0, 10*time.Minute); !errors.Is(err, ErrTermMismatch) {
		t.Fatalf("구버전 term renew 는 ErrTermMismatch 여야 합니다: %v", err)
	}

	// 현 지휘자 정상 CAS 리스 연장
	if _, err := b.RenewCoordinator("agy", 1, 45*time.Minute); err != nil {
		t.Fatalf("RenewCoordinator(agy) 실패: %v", err)
	}

	// 운영자 직접 지정은 활성 지휘자를 즉시 교체한다(#105 규칙 2)
	l2, err := b.AssignCoordinator("user", "hermes", "사용자 긴급 지정", 20*time.Minute, []string{"codex", "claude", "hermes"})
	if err != nil || l2.Term != 2 || l2.Leader != "hermes" || l2.PreviousLeader != "agy" || l2.AssignedBy != "user" {
		t.Fatalf("운영자 즉시 교체 실패: %+v, err=%v", l2, err)
	}

	// 개방 이양(*) 후 이전 지휘자의 늦은 renew / 재handoff 차단
	openHandoff, err := b.HandoffCoordinator("hermes", "", 2, "할당량 소진", 0)
	if err != nil || openHandoff.HandedOffTo != "*" {
		t.Fatalf("개방 이양 실패: %+v, err=%v", openHandoff, err)
	}
	if _, err := b.RenewCoordinator("hermes", 2, 10*time.Minute); !errors.Is(err, ErrLeaseHandedOff) {
		t.Fatalf("개방 이양 뒤 renew 는 ErrLeaseHandedOff 여야 합니다: %v", err)
	}
	if _, err := b.HandoffCoordinator("hermes", "codex", 2, "취소 시도", 10*time.Minute); !errors.Is(err, ErrLeaseHandedOff) {
		t.Fatalf("개방 이양 뒤 재이양은 ErrLeaseHandedOff 여야 합니다: %v", err)
	}

	// 개방 이양 뒤에는 승인된 승계 1순위(opencode)만 claim 가능, 비승인 후보(codex)는 거절
	if _, err := b.SetApprovedSuccession("user", []string{"opencode", "codex"}); err != nil {
		t.Fatalf("SetApprovedSuccession 실패: %v", err)
	}
	if _, err := b.ClaimCoordinator("codex", 2, 15*time.Minute, "2순위 선점 시도", nil, false, allEligible("opencode", "codex"), nil); !errors.Is(err, ErrSuccessionDenied) {
		t.Fatalf("1순위가 가용할 때 2순위 claim 은 ErrSuccessionDenied 여야 합니다: %v", err)
	}
	l3, err := b.ClaimCoordinator("opencode", 2, 15*time.Minute, "이양 승계", nil, false, allEligible("opencode", "codex"), nil)
	if err != nil || l3.Term != 3 || l3.Leader != "opencode" || l3.AssignedBy != "succession" {
		t.Fatalf("승인 승계 실패: %+v, err=%v", l3, err)
	}

	// 현 지휘자의 직접 이양(권한 부여)
	l4, err := b.HandoffCoordinator("opencode", "claude", 3, "직접 이양", 30*time.Minute)
	if err != nil || l4.Term != 4 || l4.Leader != "claude" || l4.PreviousLeader != "opencode" || l4.AssignedBy != "handoff" {
		t.Fatalf("직접 이양 실패: %+v, err=%v", l4, err)
	}

	// TTL 만료 후에는 renew/handoff 불가, 승계 규칙 통과 후보만 claim 가능
	l5, err := b.HandoffCoordinator("claude", "agy", 4, "단기 리스", 1*time.Millisecond)
	if err != nil || l5.Term != 5 {
		t.Fatalf("단기 이양 실패: %+v, err=%v", l5, err)
	}
	time.Sleep(15 * time.Millisecond)
	if _, err := b.RenewCoordinator("agy", 5, 10*time.Minute); !errors.Is(err, ErrLeaseExpired) {
		t.Fatalf("만료된 리스 renew 는 ErrLeaseExpired 여야 합니다: %v", err)
	}
	if _, err := b.HandoffCoordinator("agy", "codex", 5, "만료 이양", 10*time.Minute); !errors.Is(err, ErrLeaseExpired) {
		t.Fatalf("만료된 리스 handoff 는 ErrLeaseExpired 여야 합니다: %v", err)
	}
	// opencode 비가용이면 다음 순위 codex 가 승계
	l6, err := b.ClaimCoordinator("codex", 5, 15*time.Minute, "만료 승계", nil, false, allEligible("codex"), nil)
	if err != nil || l6.Term != 6 || l6.Leader != "codex" {
		t.Fatalf("만료 후 승계 claim 실패: %+v, err=%v", l6, err)
	}
}

func TestCoordinatorAbsenceRevocationAndSuccessionOrder(t *testing.T) {
	b := New(filepath.Join(t.TempDir(), "board.json"))
	l1, err := b.AssignCoordinator("user", "claude", "초기 지정", time.Hour, []string{"claude", "agy", "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.SetCoordinatorDeputy("claude", "agy", "부지휘자 임명"); err != nil {
		t.Fatalf("현 지휘자 부지휘자 지정 실패: %v", err)
	}
	if _, err := b.SetCoordinatorDeputy("codex", "codex", "비지휘자 시도"); !errors.Is(err, ErrCoordForbidden) {
		t.Fatalf("비지휘자 부지휘자 지정은 ErrCoordForbidden 여야 합니다: %v", err)
	}
	if _, err := b.SetApprovedSuccession("claude", []string{"codex"}); !errors.Is(err, ErrCoordForbidden) {
		t.Fatalf("비운영자 승인 목록 변경은 ErrCoordForbidden 여야 합니다: %v", err)
	}
	if _, err := b.SetApprovedSuccession("user", []string{"codex", "agy"}); err != nil {
		t.Fatalf("운영자 승인 목록 설정 실패: %v", err)
	}

	// 179초 경과: 아직 부재 아님
	before := time.Unix(0, int64((l1.LastHeartbeat+179)*1e9))
	res, err := b.EnforceAbsenceAndSucceed(before, DefaultCoordinatorAbsentAfter, time.Hour, allEligible("agy", "codex"), nil)
	if err != nil || res.Revoked {
		t.Fatalf("179초 경과 시 박탈되면 안 됨: res=%+v, err=%v", res, err)
	}

	// 181초 경과: 지정 부지휘자 agy 가 적격이면 승인 목록 1순위 codex 보다 먼저 승계
	after := time.Unix(0, int64((l1.LastHeartbeat+181)*1e9))
	res, err = b.EnforceAbsenceAndSucceed(after, DefaultCoordinatorAbsentAfter, time.Hour, allEligible("agy", "codex"), nil)
	if err != nil || !res.Revoked || !res.Succeeded || res.SuccessionSource != "deputy" || res.NewLease.Leader != "agy" || res.NewLease.Term != 2 {
		t.Fatalf("부지휘자 우선 승계 불일치: res=%+v, err=%v", res, err)
	}

	// 다음 181초 경과 시 부지휘자 자신이 absent 로 박탈되면 승인 목록에서 다음 적격 후보(codex)로 승계
	after2 := time.Unix(0, int64((res.NewLease.LastHeartbeat+181)*1e9))
	res2, err := b.EnforceAbsenceAndSucceed(after2, DefaultCoordinatorAbsentAfter, time.Hour, allEligible("agy", "codex"), nil)
	if err != nil || !res2.Revoked || !res2.Succeeded || res2.SuccessionSource != "approved_succession" || res2.NewLease.Leader != "codex" || res2.NewLease.Term != 3 {
		t.Fatalf("승인 목록 승계 불일치: res2=%+v, err=%v", res2, err)
	}

	// 다음 181초 경과 시 적격 후보가 없으면 박탈·공석(revoked: absent), 전임 지휘자 자동 복귀 차단
	after3 := time.Unix(0, int64((res2.NewLease.LastHeartbeat+181)*1e9))
	res3, err := b.EnforceAbsenceAndSucceed(after3, DefaultCoordinatorAbsentAfter, time.Hour, map[string]AgentEligibility{
		"codex": {Registered: true, Available: true, CoordinatorCapable: true}, // 전임 부재 지휘자 본인
		"agy":   {Registered: true, Available: false, CoordinatorCapable: true},
	}, nil)
	if err != nil || !res3.Revoked || res3.Succeeded || res3.RevokedLease.Revoked != "absent" {
		t.Fatalf("공석 처리 불일치: res3=%+v, err=%v", res3, err)
	}
	if _, err := b.RenewCoordinator("codex", 3, time.Hour); !errors.Is(err, ErrLeaseRevoked) {
		t.Fatalf("박탈된 전임 지휘자 renew 는 ErrLeaseRevoked 여야 합니다: %v", err)
	}
	if _, err := b.ClaimCoordinator("codex", 3, time.Hour, "자동 복귀 시도", nil, false, allEligible("codex"), nil); !errors.Is(err, ErrRevokedLeaderCannotReclaim) {
		t.Fatalf("박탈된 전임 지휘자 claim 은 ErrRevokedLeaderCannotReclaim 이어야 합니다: %v", err)
	}
}

func TestCoordinatorConcurrentClaimSplitBrainPrevention(t *testing.T) {
	store := filepath.Join(t.TempDir(), "board.json")
	b := New(store)
	if _, err := b.SetApprovedSuccession("user", []string{"agy"}); err != nil {
		t.Fatal(err)
	}
	eligible := allEligible("agy", "codex", "claude", "hermes")

	var wg sync.WaitGroup
	winners := make(chan string, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if lease, err := New(store).ClaimCoordinator("agy", 0, time.Hour, "동시 경쟁", []string{"agy", "codex"}, false, eligible, nil); err == nil && lease.Term == 1 {
				winners <- lease.Leader
			}
		}()
	}
	wg.Wait()
	close(winners)

	if got := len(winners); got != 1 {
		t.Fatalf("CAS expected_term=0 동시 경쟁 승자는 정확히 1명이어야 합니다: got=%d", got)
	}
	cur, err := New(store).GetCoordinator()
	if err != nil || cur == nil || cur.Term != 1 {
		t.Fatalf("저장된 최종 리스 확인 실패: cur=%v, err=%v", cur, err)
	}
}

func TestCoordinatorStatus(t *testing.T) {
	now := time.Unix(1000, 0)
	cases := []struct {
		name  string
		lease *CoordinatorLease
		want  string
	}{
		{name: "없음", lease: nil, want: "vacant"},
		{name: "활성", lease: &CoordinatorLease{Leader: "codex", Term: 1, LeaseUntil: 1001}, want: "active"},
		{name: "만료", lease: &CoordinatorLease{Leader: "codex", Term: 1, LeaseUntil: 999}, want: "expired"},
		{name: "개방 이양", lease: &CoordinatorLease{Leader: "codex", Term: 1, HandedOffTo: "*"}, want: "handed_off"},
		{name: "부재 박탈", lease: &CoordinatorLease{Leader: "codex", Term: 1, Revoked: "absent"}, want: "revoked"},
	}
	for _, tc := range cases {
		if got := CoordinatorStatus(tc.lease, now); got != tc.want {
			t.Errorf("%s: got=%q, 원하는 값 %q", tc.name, got, tc.want)
		}
	}
}

func TestCoordinatorLeaseSurvivesLegacyBoardRewrite(t *testing.T) {
	dir := t.TempDir()
	boardPath := filepath.Join(dir, "a2a_board.json")
	b := New(boardPath)
	first, err := b.AssignCoordinator("user", "codex", "초기 지휘", time.Hour, []string{"codex", "agy"})
	if err != nil {
		t.Fatalf("초기 AssignCoordinator 실패: %v", err)
	}

	legacyBoard := []byte(`{"tasks":[],"messages":[],"sessions":[]}`)
	if err := os.WriteFile(boardPath, legacyBoard, 0o600); err != nil {
		t.Fatalf("구버전 보드 덮어쓰기 실패: %v", err)
	}

	cur, err := New(boardPath).GetCoordinator()
	if err != nil {
		t.Fatalf("보드 덮어쓰기 뒤 GetCoordinator 실패: %v", err)
	}
	if cur == nil || cur.Term != first.Term || cur.Leader != first.Leader {
		t.Fatalf("구버전 보드 쓰기 뒤 리스가 바뀜: got=%+v want=%+v", cur, first)
	}
	if _, err := New(boardPath).ClaimCoordinator("agy", 0, time.Hour, "term 재사용", nil, false, allEligible("agy"), []string{"agy"}); !errors.Is(err, ErrTermMismatch) {
		t.Fatalf("기존 term 1 을 expected_term=0 으로 재사용하면 ErrTermMismatch 여야 합니다: %v", err)
	}
}

func TestCoordinatorMigratesLegacyBoardLease(t *testing.T) {
	dir := t.TempDir()
	boardPath := filepath.Join(dir, "a2a_board.json")
	legacy := boardState{Coordinator: &CoordinatorLease{
		Leader: "agy", Term: 7, LeaseUntil: float64(time.Now().Add(time.Hour).Unix()), UpdatedAt: 1,
		ActiveAgents: []string{"agy", "codex"},
	}}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatalf("기존 보드 JSON 생성 실패: %v", err)
	}
	if err := os.WriteFile(boardPath, raw, 0o600); err != nil {
		t.Fatalf("기존 보드 쓰기 실패: %v", err)
	}

	cur, err := New(boardPath).GetCoordinator()
	if err != nil || cur == nil || cur.Term != 7 || cur.Leader != "agy" {
		t.Fatalf("기존 보드 리스 마이그레이션 실패: cur=%+v, err=%v", cur, err)
	}
	if _, err := New(boardPath).SendMessage("codex", "agy", "마이그레이션 뒤 보드 쓰기", "sync", ""); err != nil {
		t.Fatalf("마이그레이션 뒤 SendMessage 실패: %v", err)
	}
	rewritten, err := os.ReadFile(boardPath)
	if err != nil {
		t.Fatalf("갱신된 보드 읽기 실패: %v", err)
	}
	if strings.Contains(string(rewritten), `"coordinator"`) {
		t.Fatalf("새 보드 저장이 coordinator 필드를 다시 기록함: %s", rewritten)
	}
}

func TestBroadcastSyncAndExpiredNoticeOnce(t *testing.T) {
	b := New(filepath.Join(t.TempDir(), "board.json"))

	sent, err := b.BroadcastSync("codex", []string{"agy", "hermes", "pi", "agy", " "}, "지휘 공지")
	if err != nil {
		t.Fatalf("BroadcastSync 실패: %v", err)
	}
	if len(sent) != 3 {
		t.Fatalf("전송 건수 = %d, 원하는 값 3", len(sent))
	}
	tasks, err := b.ListTasks(10)
	if err != nil || len(tasks) != 0 {
		t.Fatalf("BroadcastSync 가 태스크를 만들면 안 됨: tasks=%+v, err=%v", tasks, err)
	}

	if _, err := b.AssignCoordinator("user", "codex", "활성", time.Hour, nil); err != nil {
		t.Fatalf("AssignCoordinator 실패: %v", err)
	}
	now := time.Now()
	if expired, ok, err := b.MarkCoordinatorExpiredNotified(now); err != nil || ok || expired != nil {
		t.Fatalf("활성 리스는 만료 공지 대상이 아님: expired=%+v, ok=%v, err=%v", expired, ok, err)
	}
	future := now.Add(2 * time.Hour)
	expired, ok, err := b.MarkCoordinatorExpiredNotified(future)
	if err != nil || !ok || expired == nil || expired.Term != 1 {
		t.Fatalf("첫 만료 공지 선점 실패: expired=%+v, ok=%v, err=%v", expired, ok, err)
	}
	if again, ok2, err := b.MarkCoordinatorExpiredNotified(future); err != nil || ok2 || again != nil {
		t.Fatalf("같은 임기 중복 만료 공지 차단 실패: again=%+v, ok=%v, err=%v", again, ok2, err)
	}
}
