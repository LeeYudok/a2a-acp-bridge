package cli

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

func TestAskWorkAndRollcallCLI(t *testing.T) {
	t.Setenv("A2A_AGENTS_FILE", filepath.Join(t.TempDir(), "agents.json"))
	b := board.New(filepath.Join(t.TempDir(), "board.json"))
	d := &dispatch.Dispatcher{Board: b, Caller: "agy", DefaultCwd: t.TempDir()}
	ctx := context.Background()

	if _, err := b.ClaimCoordinator("claude", 0, time.Hour, "지휘", []string{"claude", "agy", "codex"}, false, map[string]board.AgentEligibility{
		"claude": {Registered: true, Available: true, CoordinatorCapable: true},
		"agy":    {Registered: true, Available: true, CoordinatorCapable: true},
		"codex":  {Registered: true, Available: true, CoordinatorCapable: true},
	}, []string{"claude"}); err != nil {
		t.Fatal(err)
	}
	if err := runAskWorkCmd(ctx, d, d.DefaultCwd, []string{
		"-from", "agy", "-session", "agy-cli", "-capabilities", "구현,리뷰", "-quota", "80%", "일 요청",
	}); err != nil {
		t.Fatalf("ask-work 실패: %v", err)
	}
	if err := runAskWorkCmd(ctx, d, d.DefaultCwd, []string{"status", "-status", "pending"}); err != nil {
		t.Fatalf("ask-work status 실패: %v", err)
	}
	if err := runAskWorkCmd(ctx, d, d.DefaultCwd, []string{"forbid", "-from", "claude", "-issues", "#99,105", "-scopes", "coord.go"}); err != nil {
		t.Fatalf("ask-work forbid 실패: %v", err)
	}
	if err := runAskWorkCmd(ctx, d, d.DefaultCwd, []string{"check"}); err != nil {
		t.Fatalf("ask-work check 실패: %v", err)
	}

	if err := runRollcallCmd(ctx, d, []string{"-from", "claude", "-targets", "agy,codex", "-timeout", "3m"}); err != nil {
		t.Fatalf("rollcall start 실패: %v", err)
	}
	if err := runRollcallCmd(ctx, d, []string{"respond", "-from", "agy", "-state", "idle", "-quota", "90%"}); err != nil {
		t.Fatalf("rollcall respond 실패: %v", err)
	}
	if err := runRollcallCmd(ctx, d, []string{"status"}); err != nil {
		t.Fatalf("rollcall status 실패: %v", err)
	}
	if err := runRollcallCmd(ctx, d, []string{"check"}); err != nil {
		t.Fatalf("rollcall check 실패: %v", err)
	}
	if err := runRollcallCmd(ctx, d, []string{"progress-check", "-after", "10m"}); err != nil {
		t.Fatalf("rollcall progress-check 실패: %v", err)
	}

	for _, tplName := range []string{"request_work", "rollcall"} {
		if err := runMsgTemplateCmd([]string{tplName}); err != nil {
			t.Fatalf("msg-template %s 실패: %v", tplName, err)
		}
	}
	if missing := board.CheckMessageContract(board.IntentRequestWork, msgTemplates["request_work"]); len(missing) != 0 {
		t.Fatalf("request_work 템플릿 계약 누락 = %v", missing)
	}
}

func TestDiffBoardEmitsWorkRequestAndRollcallEvents(t *testing.T) {
	prev := board.Snapshot{
		WorkRequests: []board.WorkRequest{{RequestID: "wreq-1", FromAgent: "agy", ToAgent: "claude", Status: board.WorkRequestPending}},
		Rollcalls: []board.Rollcall{{
			RollcallID: "rc-1", Kind: board.RollcallKindRollcall, Initiator: "claude",
			Targets: []board.RollcallTarget{
				{Agent: "agy", MessageID: "m1", Status: board.RollcallPending},
				{Agent: "codex", MessageID: "m2", Status: board.RollcallPending},
			},
		}},
	}
	cur := board.Snapshot{
		WorkRequests: []board.WorkRequest{
			{RequestID: "wreq-1", FromAgent: "agy", ToAgent: "claude", Status: board.WorkRequestUnanswered},
			{RequestID: "wreq-2", FromAgent: "codex", ToAgent: "claude", Status: board.WorkRequestPending},
		},
		Rollcalls: []board.Rollcall{{
			RollcallID: "rc-1", Kind: board.RollcallKindRollcall, Initiator: "claude",
			Targets: []board.RollcallTarget{
				{Agent: "agy", MessageID: "m1", Status: board.RollcallResponded, Mismatch: true, MismatchReason: "board=working, reported=idle"},
				{Agent: "codex", MessageID: "m2", Status: board.RollcallUnresponsive},
			},
		}},
	}
	evs := diffBoard(prev, cur, "claude", false)
	if len(evs) != 4 {
		t.Fatalf("watch 이벤트 수 = %d, want 4 (%+v)", len(evs), evs)
	}
	if evs[0].Type != "work_request" || evs[0].Op != "unanswered" {
		t.Fatalf("ev[0] = %+v, want work_request/unanswered", evs[0])
	}
	if evs[1].Type != "work_request" || evs[1].Op != "new" {
		t.Fatalf("ev[1] = %+v, want work_request/new", evs[1])
	}
	if evs[2].Type != "rollcall" || evs[2].Op != "mismatch" {
		t.Fatalf("ev[2] = %+v, want rollcall/mismatch", evs[2])
	}
	if evs[3].Type != "rollcall" || evs[3].Op != "unresponsive" {
		t.Fatalf("ev[3] = %+v, want rollcall/unresponsive", evs[3])
	}
}
