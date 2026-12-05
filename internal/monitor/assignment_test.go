package monitor

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

func TestBuildIncludesIdleSessionsPendingWorkRequestsAndRollcalls(t *testing.T) {
	now := time.Date(2026, 12, 5, 4, 0, 0, 0, time.UTC)
	nowSec := float64(now.UnixNano()) / 1e9
	raw := board.Snapshot{
		Tasks: []board.Task{
			{TaskID: "task-agy-busy", Assignee: "agy", Creator: "claude", Title: "SECRET TITLE", State: "working", SessionRef: "sid-agy-1", UpdatedAt: nowSec - 30},
		},
		Sessions: []board.NamedSession{
			{Name: "agy-busy", Agent: "agy", SessionID: "sid-agy-1", Cwd: "/secret/path", UpdatedAt: nowSec - 30},
			{Name: "agy-free", Agent: "agy", SessionID: "sid-agy-2", Cwd: "/secret/path2", UpdatedAt: nowSec - 400},
		},
		WorkRequests: []board.WorkRequest{
			{
				RequestID: "wreq-1", MessageID: "msg-secret-req", TaskID: "task-req-1",
				FromAgent: "agy", ToAgent: "claude", Session: "agy-free",
				Capabilities: []string{"구현", "리뷰"}, ActiveTasks: 0,
				Status: board.WorkRequestPending, CreatedAt: nowSec - 240, DeadlineAt: nowSec - 60,
			},
			{
				RequestID: "wreq-done", FromAgent: "codex", ToAgent: "claude",
				Status: board.WorkRequestAnswered, CreatedAt: nowSec - 600, DeadlineAt: nowSec - 420,
			},
		},
		Rollcalls: []board.Rollcall{
			{
				RollcallID: "rc-1", Kind: board.RollcallKindRollcall, Initiator: "claude",
				CreatedAt: nowSec - 240, DeadlineAt: nowSec - 60,
				Targets: []board.RollcallTarget{
					{Agent: "agy", Session: "agy-free", Status: board.RollcallResponded, BoardState: "working", ReportedState: "idle", Mismatch: true, RecommendedAction: "assign_work"},
					{Agent: "codex", Status: board.RollcallPending, BoardState: "idle"},
				},
			},
		},
	}
	cards := []agents.Card{{ID: "agy", Name: "AGY"}, {ID: "codex", Name: "Codex"}, {ID: "claude", Name: "Claude"}}
	snap := Build(raw, cards, now, 5*time.Minute)

	// agy-free (1) + codex(열린 세션 없음, idle -> 1) + claude(열린 세션 없음, idle -> 1) = 3
	if snap.IdleSessionCount != 3 {
		t.Fatalf("IdleSessionCount = %d, want 3", snap.IdleSessionCount)
	}
	// pending 이지만 마감이 지난 wreq-1 은 읽기 전용 스냅샷에서 unanswered 로 보이고, answered 인 wreq-done 은 제외
	if len(snap.PendingWorkRequests) != 1 || snap.PendingWorkRequests[0].RequestID != "wreq-1" || snap.PendingWorkRequests[0].Status != board.WorkRequestUnanswered {
		t.Fatalf("PendingWorkRequests = %+v, want wreq-1 unanswered", snap.PendingWorkRequests)
	}
	// 마감 지난 codex 는 읽기 전용 스냅샷에서 unresponsive 로 표시된다
	if len(snap.Rollcalls) != 1 || snap.Rollcalls[0].UnresponsiveCount != 1 || snap.Rollcalls[0].MismatchCount != 1 {
		t.Fatalf("Rollcalls = %+v, want unresponsive=1 mismatch=1", snap.Rollcalls)
	}
	if snap.Rollcalls[0].Targets[1].Status != board.RollcallUnresponsive {
		t.Fatalf("codex target = %+v, want unresponsive", snap.Rollcalls[0].Targets[1])
	}

	rawJSON, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	body := string(rawJSON)
	for _, secret := range []string{"SECRET TITLE", "/secret/path", "sid-agy-1", "sid-agy-2", "msg-secret-req"} {
		if strings.Contains(body, secret) {
			t.Fatalf("monitor snapshot leaked %q: %s", secret, body)
		}
	}
	// 빈 슬라이스 보증 확인
	emptyJSON, err := json.Marshal(Build(board.Snapshot{}, nil, now, 0))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"pending_work_requests":[]`, `"rollcalls":[]`} {
		if !strings.Contains(string(emptyJSON), want) {
			t.Fatalf("empty snapshot missing %s: %s", want, emptyJSON)
		}
	}
}
