package board

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWorkRequestLifecycleAndContract(t *testing.T) {
	useContract(t, ContractWarn)
	b := New(filepath.Join(t.TempDir(), "board.json"))

	// 원래 작업에 input-required 와 미읽음 리뷰 지적이 있으면 자동 감지된다(#112 항목 5)
	if _, err := b.UpsertTask("claude", "agy", "원래 작업", "input-required", "task-orig-1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := b.SendMessage("codex", "agy", "VERDICT: ISSUE\nEVIDENCE: internal/board/board.go:1\nUNVERIFIED: 없음", "review", "task-orig-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.UpsertTask("claude", "agy", "진행 중", "working", "task-active-1", ""); err != nil {
		t.Fatal(err)
	}

	req, msg, err := b.RecordWorkRequest(context.Background(), WorkRequest{
		FromAgent: "agy", ToAgent: "claude", Session: "agy-main",
		Capabilities: []string{"구현", "리뷰"}, RemainingQuota: "80%", ActiveTasks: -1,
	}, "대기 중", 3*time.Minute)
	if err != nil {
		t.Fatalf("RecordWorkRequest 실패: %v", err)
	}
	if req.ActiveTasks != 1 || !req.HasPendingOriginal || len(req.PendingItems) < 2 {
		t.Fatalf("원래 작업·활성 수 감지 실패: %+v", req)
	}
	if len(msg.ContractMissing) != 0 {
		t.Fatalf("request_work 계약 누락 = %v, 원하는 값 없음", msg.ContractMissing)
	}
	if missing := CheckMessageContract(IntentRequestWork, "놀고 있어요"); !slices.Equal(missing, []string{"capabilities", "pending_items"}) {
		t.Fatalf("부실한 request_work 계약 누락 = %v", missing)
	}

	// 지휘자가 reply_to 로 답하면 answered 로 바뀐다
	reply, err := b.SendReply("claude", "", "줄 일 없음: 현재 PR 머지 대기 중\nEVIDENCE: internal/board/board.go:1\nUNVERIFIED: 없음", "reply", msg.MessageID)
	if err != nil {
		t.Fatalf("지휘자 답장 실패: %v", err)
	}
	list, err := b.ListWorkRequests("", 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListWorkRequests = %+v, %v", list, err)
	}
	if list[0].Status != WorkRequestAnswered || list[0].ReplyMessageID != reply.MessageID || list[0].Resolution != "no_work" {
		t.Fatalf("답변 반영 실패: %+v", list[0])
	}
}

func TestWorkRequestTimeoutAndSelfClaimGuards(t *testing.T) {
	b := New(filepath.Join(t.TempDir(), "board.json"))

	// 미완 항목이 있는 요청은 타임아웃 뒤에도 스스로 새 이슈를 집을 수 없다
	reqPendingOrig, _, err := b.RecordWorkRequest(context.Background(), WorkRequest{
		FromAgent: "codex", ToAgent: "claude", PendingItems: []string{"PR #12 리뷰 지적"}, ActiveTasks: 0,
	}, "", 3*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	// 미완 항목이 없는 깨끗한 요청
	reqClean, _, err := b.RecordWorkRequest(context.Background(), WorkRequest{
		FromAgent: "agy", ToAgent: "claude", Capabilities: []string{"구현"}, ActiveTasks: 0,
	}, "", 3*time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	// 마감 전에는 스스로 집을 수 없다
	if _, _, err := b.ClaimWorkRequest(reqClean.RequestID, "agy", "#112", "claude", "공지"); !errors.Is(err, ErrSelfClaimNotAllowed) {
		t.Fatalf("pending 상태 self-claim 에러 = %v, 원하는 값 ErrSelfClaimNotAllowed", err)
	}

	// 4분 뒤 만료 처리 -> unanswered
	expired, err := b.ExpireWorkRequests(time.Now().Add(4 * time.Minute))
	if err != nil || len(expired) != 2 {
		t.Fatalf("ExpireWorkRequests = %d건, err=%v (원하는 값 2건)", len(expired), err)
	}

	// 원래 작업 미완 항목이 있으면 self-claim 거절
	if _, _, err := b.ClaimWorkRequest(reqPendingOrig.RequestID, "codex", "#120", "claude", "공지"); !errors.Is(err, ErrSelfClaimNotAllowed) {
		t.Fatalf("미완 항목 보유 self-claim 에러 = %v, 원하는 값 ErrSelfClaimNotAllowed", err)
	}

	// 깨끗한 unanswered 요청은 self-claim 성공 + 보드 공지
	claimed, announce, err := b.ClaimWorkRequest(reqClean.RequestID, "agy", "#120", "claude", "담당 없는 이슈 #120 을 스스로 착수합니다")
	if err != nil {
		t.Fatalf("self-claim 실패: %v", err)
	}
	if claimed.Status != WorkRequestSelfClaimed || claimed.ClaimedIssue != "#120" || announce.Intent != "sync" {
		t.Fatalf("self-claim 결과 불일치: req=%+v msg=%+v", claimed, announce)
	}
}

func TestSelectSelfClaimIssueFiltersOwnerPriorityAndForbidden(t *testing.T) {
	policy := ClaimPolicy{
		ForbiddenIssues: []int{10},
		ForbiddenScopes: []string{"internal/board/board.go", "conflict-area"},
	}
	candidates := []OpenIssue{
		{Number: 10, Title: "금지 이슈", Labels: []string{"P0"}},
		{Number: 11, Title: "이미 담당 있음", Labels: []string{"P0", "owner:claude"}},
		{Number: 12, Title: "우선순위 없음", Labels: []string{"enhancement"}},
		{Number: 13, Title: "충돌 금지 범위", Labels: []string{"priority:p0"}, Body: "internal/board/board.go 수정"},
		{Number: 14, Title: "보통 이슈", Labels: []string{"priority:medium"}},
		{Number: 15, Title: "높은 우선순위", Labels: []string{"P1"}},
		{Number: 16, Title: "같은 P1 더 늦은 번호", Labels: []string{"priority:high"}},
	}
	chosen, label, ok := SelectSelfClaimIssue(candidates, policy)
	if !ok || chosen.Number != 15 || label != "P1" {
		t.Fatalf("선택된 이슈 = %+v (label=%q, ok=%v), 원하는 값 #15 P1", chosen, label, ok)
	}
}

func TestRollcallReconcileUnresponsiveAndStaleProgress(t *testing.T) {
	useContract(t, ContractWarn)
	b := New(filepath.Join(t.TempDir(), "board.json"))

	// 보드상 codex 와 agy 는 working, claude 는 idle
	if _, err := b.UpsertTask("claude", "codex", "push 막힘 작업", "working", "task-codex-1", "s-codex"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.UpsertTask("claude", "agy", "실제론 놀고 있음", "working", "task-agy-1", "s-agy"); err != nil {
		t.Fatal(err)
	}

	rc, msgs, err := b.StartRollcall("claude", RollcallKindRollcall, []RollcallTargetSpec{
		{Agent: "codex", Session: "s-codex", Availability: "available"},
		{Agent: "agy", Session: "s-agy", Availability: "limited"},
		{Agent: "pi", Availability: "available"},
	}, 3*time.Minute, func(s RollcallTargetSpec) string {
		return "점호: 지금 하는 일·막힌 것·남은 사용량·놀고 있는지 보고(EVIDENCE/UNVERIFIED)"
	})
	if err != nil || len(msgs) != 3 {
		t.Fatalf("StartRollcall 실패: len=%d err=%v", len(msgs), err)
	}

	// codex 는 blocked 보고 -> board=working 과 불일치 + coordinator_unblock
	if _, err := b.SendReply("codex", "", "상태: blocked\n지금 하는 일: #112 PR push\n막힌 것: github.com DNS 실패\n남은 사용량: 70%\nEVIDENCE: internal/board/rollcall.go:1\nUNVERIFIED: 없음", "reply", msgs[0].MessageID); err != nil {
		t.Fatal(err)
	}
	// agy 는 idle 보고 + 카드 availability=limited -> board=working 불일치 + AvailabilityDrift + assign_work
	if _, err := b.SendReply("agy", "", "상태: idle\n지금 하는 일: 없음\n막힌 것: 없음\n남은 사용량: 90%\n미완 항목: 없음\nEVIDENCE: internal/board/board.go:1\nUNVERIFIED: 없음", "reply", msgs[1].MessageID); err != nil {
		t.Fatal(err)
	}

	// pi 는 3분 동안 무응답 -> unresponsive
	expired, err := b.ExpireRollcalls(time.Now().Add(4 * time.Minute))
	if err != nil || len(expired) != 1 {
		t.Fatalf("ExpireRollcalls = %d건, err=%v", len(expired), err)
	}
	got, err := b.GetRollcall(rc.RollcallID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Targets[0].Mismatch || got.Targets[0].RecommendedAction != "coordinator_unblock" || !strings.Contains(got.Targets[0].Blocker, "DNS") {
		t.Fatalf("codex 대조 결과 불일치: %+v", got.Targets[0])
	}
	if !got.Targets[1].Mismatch || !got.Targets[1].AvailabilityDrift || got.Targets[1].RecommendedAction != "assign_work" || got.Targets[1].Evidence != EvidencePresent {
		t.Fatalf("agy 대조 결과 불일치: %+v", got.Targets[1])
	}
	if got.Targets[2].Status != RollcallUnresponsive || got.Targets[2].UnresponsiveAt == 0 {
		t.Fatalf("pi 무응답 표시 불일치: %+v", got.Targets[2])
	}

	// 10분 이상 갱신 없는 working 작업 탐지 + 중복 진척 확인 방지
	stale, err := b.StaleWorkingTasks(time.Now().Add(15*time.Minute), 10*time.Minute)
	if err != nil || len(stale) != 2 {
		t.Fatalf("StaleWorkingTasks = %d건, err=%v (원하는 값 2건)", len(stale), err)
	}
	beforeCheck, err := b.GetTask("task-codex-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.StartRollcall("claude", RollcallKindProgressCheck, []RollcallTargetSpec{
		{Agent: "codex", TaskID: "task-codex-1"},
	}, 3*time.Minute, func(RollcallTargetSpec) string { return "진척 확인" }); err != nil {
		t.Fatal(err)
	}
	afterCheck, err := b.GetTask("task-codex-1")
	if err != nil || afterCheck.UpdatedAt != beforeCheck.UpdatedAt {
		t.Fatalf("progress_check 가 작업자 UpdatedAt 을 덮어씀: before=%v after=%v", beforeCheck.UpdatedAt, afterCheck.UpdatedAt)
	}
	// 방금 progress_check 보낸 task-codex-1 은 같은 10분 창(now+5분)에서 제외된다
	if err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		old := float64(time.Now().Add(-15*time.Minute).UnixNano()) / 1e9
		for i := range st.Tasks {
			if st.Tasks[i].TaskID == "task-codex-1" || st.Tasks[i].TaskID == "task-agy-1" {
				st.Tasks[i].UpdatedAt = old
			}
		}
		return b.save(st)
	}); err != nil {
		t.Fatal(err)
	}
	staleNow, err := b.StaleWorkingTasks(time.Now().Add(2*time.Minute), 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(staleNow) != 1 || staleNow[0].TaskID != "task-agy-1" {
		t.Fatalf("중복 진척 확인 필터 결과 = %+v, 원하는 값 task-agy-1 1건", staleNow)
	}
}
