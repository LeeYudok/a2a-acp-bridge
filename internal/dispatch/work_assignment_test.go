package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/notify"
)

func eligibleAgents(ids ...string) map[string]board.AgentEligibility {
	out := make(map[string]board.AgentEligibility, len(ids))
	for _, id := range ids {
		out[id] = board.AgentEligibility{Registered: true, Available: true, CoordinatorCapable: true}
	}
	return out
}

func TestWorkAssignmentPullEscalateForbidAndClaim(t *testing.T) {
	fastNotifyRetry(t)
	t.Setenv("A2A_AGENTS_FILE", filepath.Join(t.TempDir(), "agents.json"))
	writeJobsOffContract(t, `{"notify":{"enabled":true,"states":["input-required"]},"work_assignment":{"response_timeout":"3m","deputy_agent":"codex"}}`)

	rec := &recordingNotifier{}
	d := newTestDispatcher(t, nil)
	d.Notifier = rec
	ctx := context.Background()

	// claude 가 활성 지휘자다
	if _, err := d.Board.ClaimCoordinator("claude", 0, time.Hour, "지휘 시작", []string{"claude", "agy", "codex"}, false, eligibleAgents("claude", "agy", "codex"), []string{"claude"}); err != nil {
		t.Fatal(err)
	}

	// 비지휘자(agy)는 forbid 설정을 할 수 없다
	if _, err := d.CallTool(ctx, "a2a_request_work", map[string]any{
		"action": "forbid", "from_agent": "agy", "forbidden_issues": []int{99},
	}); err == nil {
		t.Fatal("비지휘자의 forbid 호출이 허용됨")
	}

	// 지휘자(claude)가 충돌 이슈 #99 와 금지 범위 설정
	if _, err := d.CallTool(ctx, "a2a_request_work", map[string]any{
		"action": "forbid", "from_agent": "claude",
		"forbidden_issues": []int{99},
		"forbidden_scopes": []string{"internal/board/coord.go"},
	}); err != nil {
		t.Fatalf("지휘자 forbid 실패: %v", err)
	}

	// agy 가 to_agent 생략하고 일 요청 -> 활성 지휘자(claude)에게 자동 라우팅
	raw, err := d.CallTool(ctx, "a2a_request_work", map[string]any{
		"from_agent":      "agy",
		"session":         "agy-idle-2",
		"capabilities":    []string{"구현", "리뷰"},
		"remaining_quota": "85%",
	})
	if err != nil {
		t.Fatalf("a2a_request_work 실패: %v", err)
	}
	reqRes := raw.(WorkRequestResult)
	if reqRes.Request.ToAgent != "claude" || reqRes.PriorityAction != "wait_for_coordinator" {
		t.Fatalf("일 요청 라우팅 불일치: %+v", reqRes)
	}

	// 4분 경과 -> unanswered + 부지휘자(codex)·사용자(user) 에스컬레이션 + notify
	sweep, err := d.SweepWorkRequests(time.Now().Add(4 * time.Minute))
	if err != nil {
		t.Fatalf("SweepWorkRequests 실패: %v", err)
	}
	d.Wait()
	if len(sweep.Unanswered) != 1 || len(sweep.Escalated) != 2 {
		t.Fatalf("미응답 에스컬레이션 불일치: %+v", sweep)
	}
	deputyInbox, err := d.Board.ReceiveInbox("codex", true, false, 10, false)
	if err != nil || deputyInbox.Total != 1 {
		t.Fatalf("부지휘자 수신함 = %+v, %v", deputyInbox, err)
	}
	userInbox, err := d.Board.ReceiveInbox("user", true, false, 10, false)
	if err != nil || userInbox.Total != 1 {
		t.Fatalf("사용자 수신함 = %+v, %v", userInbox, err)
	}
	if evs := rec.snapshot(); len(evs) != 1 || evs[0].State != notify.StateInputRequired {
		t.Fatalf("미응답 알림 = %+v, 원하는 값 input-required 1건", evs)
	}

	// 미응답 상태이므로 담당 없는 우선순위 이슈 중 금지 범위 밖의 #120 을 스스로 집는다
	claimedIssueNum := 0
	d.IssueClaimer = func(_ context.Context, _ string, num int, agentID, _ string) error {
		claimedIssueNum = num
		if agentID != "agy" {
			t.Errorf("IssueClaimer agent = %s, want agy", agentID)
		}
		return nil
	}
	claimRaw, err := d.CallTool(ctx, "a2a_request_work", map[string]any{
		"action":     "claim",
		"from_agent": "agy",
		"candidates": []board.OpenIssue{
			{Number: 99, Title: "지휘자 금지 이슈", Labels: []string{"P0"}},
			{Number: 100, Title: "충돌 범위", Body: "internal/board/coord.go 변경", Labels: []string{"P0"}},
			{Number: 101, Title: "담당 있음", Labels: []string{"P0", "owner:claude"}},
			{Number: 120, Title: "대시보드 개선", Labels: []string{"priority:high"}},
		},
	})
	if err != nil {
		t.Fatalf("self-claim 실패: %v", err)
	}
	claimRes := claimRaw.(WorkClaimResult)
	if claimRes.Issue.Number != 120 || claimedIssueNum != 120 || claimRes.Request.Status != board.WorkRequestSelfClaimed {
		t.Fatalf("self-claim 결과 불일치: %+v (claimed=%d)", claimRes, claimedIssueNum)
	}
}

func TestAutoRequestWorkOnCompleteAndIdleSession(t *testing.T) {
	t.Setenv("A2A_AGENTS_FILE", filepath.Join(t.TempDir(), "agents.json"))
	writeJobsOffContract(t, `{"work_assignment":{"auto_request_work":true,"idle_threshold":"5m","response_timeout":"3m"}}`)
	d := newTestDispatcher(t, newMockPool(t))
	if _, err := d.Board.ClaimCoordinator("claude", 0, time.Hour, "지휘", []string{"claude", "agy"}, false, eligibleAgents("claude", "agy"), []string{"claude"}); err != nil {
		t.Fatal(err)
	}

	// 위임 완료 시 자동으로 request_work 발송
	task := delegateAgy(t, d, map[string]any{"prompt": "작업 끝내기", "session_name": "agy-s1", "verify": "true"})
	if task.State != "completed" {
		t.Fatalf("태스크 상태 = %s, want completed", task.State)
	}
	reqs, err := d.Board.ListWorkRequests("", 10)
	if err != nil || len(reqs) != 1 || reqs[0].FromAgent != "agy" || reqs[0].ToAgent != "claude" {
		t.Fatalf("완료 후 자동 일 요청 불일치: %+v, err=%v", reqs, err)
	}

	// 다른 열린 세션(codex/review-sess)이 5분 이상 놀면 SweepIdleSessions 가 자동 일 요청을 보낸다
	if _, err := d.Board.UpsertSession("review-sess", "codex", "sid-codex-1", d.DefaultCwd, "", ""); err != nil {
		t.Fatal(err)
	}
	sent, err := d.SweepIdleSessions(time.Now().Add(6 * time.Minute))
	if err != nil || sent != 1 {
		t.Fatalf("SweepIdleSessions = %d건, err=%v (원하는 값 1건)", sent, err)
	}
	// 같은 세션에는 중복 발송하지 않는다
	sentAgain, err := d.SweepIdleSessions(time.Now().Add(7 * time.Minute))
	if err != nil || sentAgain != 0 {
		t.Fatalf("SweepIdleSessions 중복 발송 = %d건, err=%v", sentAgain, err)
	}
}

func TestRollcallAndProgressCheckFlow(t *testing.T) {
	fastNotifyRetry(t)
	agentsFile := filepath.Join(t.TempDir(), "agents.json")
	if err := os.WriteFile(agentsFile, []byte(`[{"id":"agy","name":"AGY","availability":"limited"},{"id":"codex","name":"Codex","availability":"available"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_AGENTS_FILE", agentsFile)
	writeJobsOffContract(t, `{"notify":{"enabled":true,"states":["input-required"]},"work_assignment":{"rollcall_timeout":"3m","progress_check_after":"10m"}}`)

	rec := &recordingNotifier{}
	d := newTestDispatcher(t, nil)
	d.Notifier = rec
	ctx := context.Background()

	if _, err := d.Board.ClaimCoordinator("claude", 0, time.Hour, "지휘", []string{"claude", "agy", "codex"}, false, eligibleAgents("claude", "agy", "codex"), []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	// agy 에 열린 세션 2개(하나는 working, 하나는 놀고 있음)
	if _, err := d.Board.UpsertSession("agy-busy", "agy", "sid-1", d.DefaultCwd, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Board.UpsertSession("agy-free", "agy", "sid-2", d.DefaultCwd, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Board.UpsertTask("claude", "agy", "긴 작업", "working", "task-long-1", "agy-busy"); err != nil {
		t.Fatal(err)
	}

	rawStart, err := d.CallTool(ctx, "a2a_rollcall", map[string]any{"action": "start", "from_agent": "claude"})
	if err != nil {
		t.Fatalf("a2a_rollcall start 실패: %v", err)
	}
	startRes := rawStart.(RollcallResult)
	if len(startRes.Rollcall.Targets) != 3 { // agy-busy, agy-free, codex
		t.Fatalf("점호 대상 수 = %d, 원하는 값 3 (%+v)", len(startRes.Rollcall.Targets), startRes.Rollcall.Targets)
	}

	// agy-free 세션이 idle 응답 -> availability=limited drift + assign_work 권장
	rawResp, err := d.CallTool(ctx, "a2a_rollcall", map[string]any{
		"action":          "respond",
		"from_agent":      "agy",
		"rollcall_id":     startRes.Rollcall.RollcallID,
		"session":         "agy-free",
		"reported_state":  "idle",
		"remaining_quota": "90%",
	})
	if err != nil {
		t.Fatalf("a2a_rollcall respond 실패: %v", err)
	}
	respRes := rawResp.(RollcallResult)
	if !slices.Contains(respRes.IdleReady, "agy/agy-free") {
		t.Fatalf("유휴 배정 가능 대상 = %v, agy/agy-free 필요", respRes.IdleReady)
	}

	// 4분 뒤 미응답 세션(agy-busy, codex)은 unresponsive 처리 + notify
	swept, err := d.SweepRollcalls(time.Now().Add(4 * time.Minute))
	if err != nil || len(swept) != 1 || swept[0].UnresponsiveCount != 2 {
		t.Fatalf("SweepRollcalls = %+v, err=%v", swept, err)
	}
	d.Wait()
	if evs := rec.snapshot(); len(evs) != 1 || !strings.Contains(evs[0].Summary, "unresponsive") {
		t.Fatalf("무응답 알림 불일치: %+v", evs)
	}

	// 15분 경과한 working 작업(task-long-1)에 stall_timeout 전에 진척 확인 질의
	probeRC, probeMsgs, err := d.CheckStaleProgress(time.Now().Add(15*time.Minute), 10*time.Minute)
	if err != nil || probeRC == nil || len(probeMsgs) != 1 || probeMsgs[0].Intent != board.IntentProgressCheck {
		t.Fatalf("CheckStaleProgress = rc=%+v msgs=%+v err=%v", probeRC, probeMsgs, err)
	}
}

func TestToolsExposeRequestWorkAndRollcall(t *testing.T) {
	props, _ := toolProps(t, "a2a_send_message")
	intent, _ := props["intent"].(map[string]any)
	enums, _ := intent["enum"].([]string)
	for _, want := range []string{"request_work", "rollcall", "progress_check"} {
		if !slices.Contains(enums, want) {
			t.Fatalf("a2a_send_message intent enum = %v, %q 누락", enums, want)
		}
	}
	toolProps(t, "a2a_request_work")
	toolProps(t, "a2a_rollcall")
}
