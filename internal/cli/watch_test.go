package cli

import (
	"strings"
	"testing"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

func TestDiffBoardEventsForNewAndReadMessages(t *testing.T) {
	prev := board.Snapshot{}
	cur := board.Snapshot{Messages: []board.Message{
		{MessageID: "m1", FromAgent: "agy", ToAgent: "codex", Content: "위임", ReadAt: 2},
	}}
	evs := diffBoard(prev, cur, "codex", false)
	if len(evs) != 2 || evs[0].Op != "new" || evs[1].Op != "read" || evs[0].MessageID != "m1" || evs[1].MessageID != "m1" {
		t.Fatalf("같은 주기의 새 메시지·읽음 이벤트 불일치: %+v", evs)
	}
	evs = diffBoard(cur, cur, "codex", false)
	if len(evs) != 0 {
		t.Fatalf("읽음 변화가 없는데 이벤트가 남았다: %+v", evs)
	}
}

func TestDiffBoardEmitsReadForSeenMessage(t *testing.T) {
	prev := board.Snapshot{Messages: []board.Message{
		{MessageID: "m1", FromAgent: "agy", ToAgent: "codex", ReadAt: 0},
	}}
	cur := board.Snapshot{Messages: []board.Message{
		{MessageID: "m1", FromAgent: "agy", ToAgent: "codex", ReadAt: 2},
	}}
	evs := diffBoard(prev, cur, "codex", false)
	if len(evs) != 1 || evs[0].Type != "message" || evs[0].Op != "read" {
		t.Fatalf("기존 메시지 읽음 이벤트 불일치: %+v", evs)
	}
}

func TestDiffBoardRespectsAgentFilterAndTaskState(t *testing.T) {
	prev := board.Snapshot{Tasks: []board.Task{{TaskID: "t1", Creator: "codex", Assignee: "agy", State: "submitted"}}}
	cur := board.Snapshot{
		Tasks: []board.Task{{TaskID: "t1", Creator: "codex", Assignee: "agy", State: "completed"}},
		Messages: []board.Message{
			{MessageID: "m2", FromAgent: "agy", ToAgent: "claude", Content: "다른 대상"},
			{MessageID: "m3", FromAgent: "codex", ToAgent: "agy", Content: "나에게 온 것"},
		},
	}
	evs := diffBoard(prev, cur, "claude", false)
	var got []string
	for _, ev := range evs {
		got = append(got, ev.Type+"/"+ev.Op)
	}
	if len(evs) != 1 || got[0] != "message/new" || evs[0].MessageID != "m2" || evs[0].ToAgent != "claude" {
		t.Fatalf("claude 필터는 m2 만 봐야 한다: %+v", evs)
	}
	all := diffBoard(prev, cur, "user", true)
	agy := diffBoard(prev, cur, "agy", false)
	if len(all) != 3 || len(agy) != 3 {
		t.Fatalf("-all 은 3 이벤트, agy 관련은 3 이벤트(m2·m3·t1)다: all=%+v agy=%+v", all, agy)
	}
	if agy[0].MessageID != "m2" || agy[1].MessageID != "m3" || agy[2].TaskID != "t1" || agy[2].State != "completed" {
		t.Fatalf("agy 관련 이벤트 순서·내용 불일치: %+v", agy)
	}
}

func TestDiffBoardEmitsCoordinatorState(t *testing.T) {
	prev := board.Snapshot{Coordinator: &board.CoordinatorLease{
		Leader: "agy", Term: 1, LeaseUntil: 100, ActiveAgents: []string{"agy", "codex"},
	}}
	cur := board.Snapshot{Coordinator: &board.CoordinatorLease{
		Leader: "codex", Term: 2, LeaseUntil: 200, PreviousLeader: "agy", Reason: "agy 응답 없음",
		ActiveAgents: []string{"agy", "codex", "claude"},
	}}
	evs := diffBoard(prev, cur, "codex", false)
	if len(evs) != 1 || evs[0].Type != "coordinator" || evs[0].Op != "state" {
		t.Fatalf("coordinator 이벤트 불일치: %+v", evs)
	}
	ev := evs[0]
	if ev.FromAgent != "agy" || ev.ToAgent != "codex" || ev.Coordinator == nil || ev.Coordinator.Term != 2 || ev.Content != "agy 응답 없음" {
		t.Fatalf("coordinator 이벤트 내용 불일치: %+v", ev)
	}
	if evs := diffBoard(prev, cur, "claude", false); len(evs) != 1 {
		t.Fatalf("active agent 는 coordinator 변화를 받아야 한다: %+v", evs)
	}
	if evs := diffBoard(prev, cur, "user", false); len(evs) != 0 {
		t.Fatalf("관련 없는 agent 에게 coordinator 변화가 노출됨: %+v", evs)
	}
}

func TestDiffPoolSlotsEmitsEventOnChange(t *testing.T) {
	intPtr := func(n int) *int { return &n }
	prev := agents.SlotSummary{
		MaxTotal: intPtr(4), Running: 0, FreeSlots: intPtr(4),
		Families: []agents.FamilySlots{
			{Family: "codex", Agents: []string{"codex", "codex-deepseek"}, Running: 0, Max: intPtr(2), FreeSlots: intPtr(2)},
		},
	}
	if ev, ok := diffPoolSlots(prev, prev); ok {
		t.Fatalf("변화 없는데 슬롯 이벤트 발생: %+v", ev)
	}
	cur := agents.SlotSummary{
		MaxTotal: intPtr(4), Running: 1, FreeSlots: intPtr(3),
		Families: []agents.FamilySlots{
			{Family: "codex", Agents: []string{"codex", "codex-deepseek"}, Running: 1, Max: intPtr(2), FreeSlots: intPtr(1)},
		},
	}
	ev, ok := diffPoolSlots(prev, cur)
	if !ok || ev.Type != "pool" || ev.Op != "slots" || ev.FreeSlots == nil ||
		*ev.FreeSlots.FreeSlots != 3 || !strings.Contains(ev.Content, "codex=1") {
		t.Fatalf("슬롯 변동 이벤트 불일치: ok=%v ev=%+v", ok, ev)
	}
}

func TestDiffBoardForSessionFiltersOwnAndBroadcastEvents(t *testing.T) {
	prev := board.Snapshot{}
	cur := board.Snapshot{
		Messages: []board.Message{
			{MessageID: "m-mine", FromAgent: "codex", ToAgent: "claude", ToSession: "sess-1", Content: "내 창 앞"},
			{MessageID: "m-other", FromAgent: "codex", ToAgent: "claude", ToSession: "sess-2", Content: "남의 창 앞"},
			{MessageID: "m-broad", FromAgent: "agy", ToAgent: "claude", Content: "종류 전체 앞"},
			{MessageID: "m-out", FromAgent: "claude", ToAgent: "agy", Content: "다른 세션이 보낸 것"},
		},
		Tasks: []board.Task{
			{TaskID: "t-mine", Creator: "claude", CreatorSession: "sess-1", Assignee: "agy", State: "completed", Title: "내 작업"},
			{TaskID: "t-other", Creator: "claude", CreatorSession: "sess-2", Assignee: "agy", State: "completed", Title: "남의 작업"},
		},
	}
	evs := diffBoardForSession(prev, cur, "claude", "sess-1", false)
	if len(evs) != 3 {
		t.Fatalf("sess-1 이벤트 수 = %d, 원하는 값 3 (m-mine, m-broad, t-mine): %+v", len(evs), evs)
	}
	if evs[0].MessageID != "m-mine" || evs[0].ToSession != "sess-1" ||
		evs[1].MessageID != "m-broad" || evs[1].ToSession != "" ||
		evs[2].TaskID != "t-mine" || evs[2].ToSession != "sess-1" {
		t.Fatalf("sess-1 이벤트 내용 불일치: %+v", evs)
	}
}
