package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

const (
	defaultWatchInterval   = 1 * time.Second
	watchHeartbeatInterval = 30 * time.Second
)

type watchEvent struct {
	Type        string                  `json:"type"`
	Op          string                  `json:"op"`
	MessageID   string                  `json:"message_id,omitempty"`
	FromAgent   string                  `json:"from_agent,omitempty"`
	ToAgent     string                  `json:"to_agent,omitempty"`
	ToSession   string                  `json:"to_session,omitempty"`
	TaskID      string                  `json:"task_id,omitempty"`
	Intent      string                  `json:"intent,omitempty"`
	State       string                  `json:"state,omitempty"`
	Content     string                  `json:"content,omitempty"`
	Coordinator *board.CoordinatorLease `json:"coordinator,omitempty"`
	WorkRequest *board.WorkRequest      `json:"work_request,omitempty"`
	Rollcall    *board.Rollcall         `json:"rollcall,omitempty"`
	// 근거·계약·채점(#95·#102). 새 메시지 이벤트에만 붙는다
	ReplyTo         string                `json:"reply_to,omitempty"`
	Evidence        string                `json:"evidence,omitempty"`
	ContractMissing []string              `json:"contract_missing,omitempty"`
	Score           *board.ReplyScore     `json:"score,omitempty"`
	FreeSlots       *dispatch.SlotSummary `json:"free_slots,omitempty"`
}

func runWatchCmd(ctx context.Context, d *dispatch.Dispatcher, rest []string) error {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	agent := fs.String("agent", "", "볼 에이전트 (agy|codex|claude|user, 기본: A2A_AGENT_ID 또는 user)")
	session := fs.String("session", "", "감시할 대화형 세션 ID(자기 세션 앞 + 종류 전체 앞 이벤트를 받는다, #89)")
	interval := fs.Duration("interval", defaultWatchInterval, "보드 폴링 주기")
	all := fs.Bool("all", false, "에이전트 필터 없이 전체 변화를 본다")
	timeout := fs.Duration("timeout", 0, "감시 지속 시간 (예: 3m, 10m). 0이면 종료 시그널까지 감시한다")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if *interval <= 0 {
		return fmt.Errorf("interval은 0보다 커야 합니다: %s", *interval)
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("watch는 위치 인자를 받지 않습니다")
	}
	target, sessionID, err := resolveWatchTarget(d, *agent, *session)
	if err != nil {
		return err
	}
	watchCtx, cancel := ctx, func() {}
	if *timeout > 0 {
		watchCtx, cancel = context.WithTimeout(ctx, *timeout)
	}
	defer cancel()
	sigCtx, stop := signal.NotifyContext(watchCtx, os.Interrupt)
	defer stop()
	var lastBeat time.Time
	if sessionID != "" {
		_, _ = d.Board.TouchAgentSessionContext(sigCtx, sessionID)
		lastBeat = time.Now()
	}
	prev, prevSlots, err := d.WatchSnapshot()
	if err != nil {
		return err
	}
	startSlots := prevSlots
	printWatchEvent(watchEvent{Type: "watch", Op: "started", ToAgent: target, ToSession: sessionID, FreeSlots: &startSlots})
	ticker := time.NewTicker(*interval)
	defer ticker.Stop()
	for {
		select {
		case <-sigCtx.Done():
			return nil
		case <-ticker.C:
			if sessionID != "" && time.Since(lastBeat) >= watchHeartbeatInterval {
				_, _ = d.Board.TouchAgentSessionContext(sigCtx, sessionID)
				lastBeat = time.Now()
			}
			cur, curSlots, err := d.WatchSnapshot()
			if err != nil {
				return err
			}
			for _, ev := range diffBoardForSession(prev, cur, target, sessionID, *all) {
				printWatchEvent(ev)
			}
			if ev, ok := diffPoolSlots(prevSlots, curSlots); ok {
				printWatchEvent(ev)
			}
			prev, prevSlots = cur, curSlots
		}
	}
}

func resolveWatchTarget(d *dispatch.Dispatcher, agentFlag, sessionFlag string) (string, string, error) {
	if sessionFlag != "" {
		sess, err := d.Board.ResolveAgentSession(sessionFlag)
		if err != nil {
			return "", "", fmt.Errorf("watch -session: %w", err)
		}
		if agentFlag != "" && agentFlag != sess.Agent {
			return "", "", fmt.Errorf("watch: -session %s 의 에이전트는 %s 인데 -agent=%s 입니다", sessionFlag, sess.Agent, agentFlag)
		}
		return sess.Agent, sess.SessionID, nil
	}
	target := agentFlag
	if target == "" {
		target = d.Caller
	}
	if target == "" {
		target = "user"
	}
	return target, "", nil
}

func printWatchEvent(ev watchEvent) {
	out, err := json.Marshal(ev)
	if err != nil {
		fmt.Printf("{\"type\":\"error\",\"op\":\"marshal\",\"content\":%q}\n", err.Error())
		return
	}
	fmt.Println(string(out))
}

// diffBoard 는 이전 스냅샷과 현재 스냅샷을 비교해 새 메시지·읽음·태스크 상태 변화를 이벤트로 돌려준다
func diffBoard(prev, cur board.Snapshot, agent string, all bool) []watchEvent {
	return diffBoardForSession(prev, cur, agent, "", all)
}

// diffBoardForSession 은 sessionID 가 있으면 자기 세션 앞 이벤트와 종류 전체 앞 메시지만 고른다(#89).
func diffBoardForSession(prev, cur board.Snapshot, agent, sessionID string, all bool) []watchEvent {
	var out []watchEvent
	prevMsgs := map[string]board.Message{}
	for _, m := range prev.Messages {
		prevMsgs[m.MessageID] = m
	}
	for _, m := range cur.Messages {
		old, seen := prevMsgs[m.MessageID]
		if !watchMessageRelevant(m, agent, sessionID, all) {
			continue
		}
		if !seen {
			out = append(out, watchEvent{
				Type: "message", Op: "new", MessageID: m.MessageID,
				FromAgent: m.FromAgent, ToAgent: m.ToAgent, ToSession: m.ToSession,
				TaskID: m.TaskID, Intent: m.Intent, Content: m.Content,
				ReplyTo: m.ReplyTo, Evidence: m.Evidence, ContractMissing: m.ContractMissing, Score: m.Score,
			})
		}
		if m.ReadAt > 0 && (!seen || old.ReadAt == 0) {
			out = append(out, watchEvent{
				Type: "message", Op: "read", MessageID: m.MessageID,
				FromAgent: m.FromAgent, ToAgent: m.ToAgent, ToSession: m.ToSession, TaskID: m.TaskID,
			})
		}
	}
	prevTasks := map[string]board.Task{}
	for _, t := range prev.Tasks {
		prevTasks[t.TaskID] = t
	}
	for _, t := range cur.Tasks {
		old, seen := prevTasks[t.TaskID]
		if !watchTaskRelevant(t, agent, sessionID, all) || (seen && old.State == t.State) {
			continue
		}
		out = append(out, watchEvent{
			Type: "task", Op: "state", TaskID: t.TaskID,
			FromAgent: t.Creator, ToAgent: t.Assignee, ToSession: t.CreatorSession, State: t.State, Content: t.Title,
		})
	}
	if ev, ok := diffCoordinator(prev.Coordinator, cur.Coordinator, agent, all); ok {
		out = append(out, ev)
	}
	out = append(out, diffWorkRequests(prev.WorkRequests, cur.WorkRequests, agent, all)...)
	out = append(out, diffRollcalls(prev.Rollcalls, cur.Rollcalls, agent, all)...)
	return out
}

func watchMessageRelevant(m board.Message, agent, sessionID string, all bool) bool {
	if all {
		return true
	}
	if sessionID == "" {
		return m.ToAgent == agent || m.FromAgent == agent
	}
	if m.ToSession != "" {
		return m.ToSession == sessionID
	}
	return m.ToAgent == agent
}

func watchTaskRelevant(t board.Task, agent, sessionID string, all bool) bool {
	if all {
		return true
	}
	if sessionID == "" {
		return t.Creator == agent || t.Assignee == agent
	}
	if t.CreatorSession != "" {
		return t.CreatorSession == sessionID
	}
	return t.Creator == agent || t.Assignee == agent
}

func diffCoordinator(prev, cur *board.CoordinatorLease, agent string, all bool) (watchEvent, bool) {
	if coordinatorEqual(prev, cur) {
		return watchEvent{}, false
	}
	if !all && !coordinatorRelevant(prev, agent) && !coordinatorRelevant(cur, agent) {
		return watchEvent{}, false
	}
	ev := watchEvent{Type: "coordinator", Op: "state"}
	if prev != nil {
		ev.FromAgent = prev.Leader
	}
	if cur != nil {
		copied := *cur
		copied.ActiveAgents = append([]string(nil), cur.ActiveAgents...)
		ev.ToAgent = copied.Leader
		ev.Content = copied.Reason
		ev.Coordinator = &copied
	}
	return ev, true
}

func coordinatorEqual(a, b *board.CoordinatorLease) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Leader == b.Leader &&
		a.Term == b.Term &&
		a.LeaseUntil == b.LeaseUntil &&
		a.UpdatedAt == b.UpdatedAt &&
		a.LastHeartbeat == b.LastHeartbeat &&
		a.PreviousLeader == b.PreviousLeader &&
		a.AssignedBy == b.AssignedBy &&
		a.Revoked == b.Revoked &&
		a.RevokedAt == b.RevokedAt &&
		a.Reason == b.Reason &&
		a.HandedOffTo == b.HandedOffTo &&
		a.CapableOverride == b.CapableOverride &&
		slices.Equal(a.ActiveAgents, b.ActiveAgents)
}

func diffPoolSlots(prev, cur dispatch.SlotSummary) (watchEvent, bool) {
	if prev.Equal(cur) {
		return watchEvent{}, false
	}
	copied := cur
	return watchEvent{
		Type:      "pool",
		Op:        "slots",
		Content:   copied.FormatSummary(),
		FreeSlots: &copied,
	}, true
}

func coordinatorRelevant(lease *board.CoordinatorLease, agent string) bool {
	if lease == nil {
		return false
	}
	if lease.Leader == agent || lease.PreviousLeader == agent || lease.HandedOffTo == agent {
		return true
	}
	for _, active := range lease.ActiveAgents {
		if active == agent {
			return true
		}
	}
	return false
}
