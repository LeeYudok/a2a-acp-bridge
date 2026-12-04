package dispatch

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// RollcallResult 는 a2a_rollcall 의 응답 요약이다(#112).
type RollcallResult struct {
	Rollcall          board.Rollcall    `json:"rollcall"`
	Messages          []board.Message   `json:"messages,omitempty"`
	UnresponsiveCount int               `json:"unresponsive_count"`
	MismatchCount     int               `json:"mismatch_count"`
	IdleReady         []string          `json:"idle_ready,omitempty"`
	BlockedTargets    []string          `json:"blocked_targets,omitempty"`
	NextActions       map[string]string `json:"next_actions,omitempty"`
}

func (d *Dispatcher) callRollcall(ctx context.Context, args map[string]any) (any, error) {
	action := strArg(args, "action", "start")
	switch action {
	case "start":
		return d.handleRollcallStart(ctx, args)
	case "status":
		rc, err := d.Board.GetRollcall(strArg(args, "rollcall_id", ""))
		if err != nil {
			return nil, fmt.Errorf("a2a_rollcall status: %w", err)
		}
		return summarizeRollcall(rc, nil), nil
	case "respond":
		return d.handleRollcallRespond(ctx, args)
	case "check":
		return d.SweepRollcalls(time.Now())
	case "progress_check":
		return d.handleProgressCheck(args)
	default:
		return nil, fmt.Errorf("a2a_rollcall: 알 수 없는 action %q (start|status|respond|check|progress_check)", action)
	}
}

func (d *Dispatcher) handleRollcallStart(ctx context.Context, args map[string]any) (RollcallResult, error) {
	cfg, _ := loadJobsConfig()
	initiator := d.caller(args)
	if actor := d.PrivilegedActor(ctx); actor != "" {
		initiator = actor
	}
	timeout := cfg.rollcallTimeout()
	if raw := strArg(args, "timeout", ""); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed <= 0 {
			return RollcallResult{}, fmt.Errorf("a2a_rollcall timeout 은 양의 시간이어야 합니다: %q", raw)
		}
		timeout = parsed
	}
	explicitTargets, err := stringList(args["targets"])
	if err != nil {
		return RollcallResult{}, fmt.Errorf("a2a_rollcall targets: %w", err)
	}
	specs := d.discoverRollcallTargets(initiator, explicitTargets)
	if len(specs) == 0 {
		return RollcallResult{}, fmt.Errorf("a2a_rollcall: 점호 대상 에이전트 또는 열린 세션이 없습니다")
	}
	rc, msgs, err := d.Board.StartRollcall(initiator, board.RollcallKindRollcall, specs, timeout, rollcallPrompt)
	if err != nil {
		return RollcallResult{}, fmt.Errorf("a2a_rollcall: %w", err)
	}
	return summarizeRollcall(rc, msgs), nil
}

func (d *Dispatcher) handleRollcallRespond(ctx context.Context, args map[string]any) (RollcallResult, error) {
	from := d.caller(args)
	if actor := d.PrivilegedActor(ctx); actor != "" {
		from = actor
	}
	rc, err := d.Board.GetRollcall(strArg(args, "rollcall_id", ""))
	if err != nil {
		return RollcallResult{}, fmt.Errorf("a2a_rollcall respond: %w", err)
	}
	session := strArg(args, "session", "")
	targetMsgID := ""
	for _, t := range rc.Targets {
		if t.Agent == from && (session == "" || t.Session == session) {
			targetMsgID = t.MessageID
			break
		}
	}
	if targetMsgID == "" {
		return RollcallResult{}, fmt.Errorf("a2a_rollcall respond: 점호 %s 대상에 %s(세션=%q)가 없습니다", rc.RollcallID, from, session)
	}
	content := buildRollcallReplyContent(args)
	if content == "" {
		return RollcallResult{}, fmt.Errorf("a2a_rollcall respond: content 또는 reported_state 가 필요합니다")
	}
	msg, err := d.Board.SendContractMessage(ctx, board.Message{
		FromAgent: from,
		Intent:    "reply",
		ReplyTo:   targetMsgID,
		Content:   content,
	}, from == board.OperatorAgent)
	if err != nil {
		return RollcallResult{}, fmt.Errorf("a2a_rollcall respond: %w", err)
	}
	updated, err := d.Board.GetRollcall(rc.RollcallID)
	if err != nil {
		return RollcallResult{}, err
	}
	return summarizeRollcall(updated, []board.Message{msg}), nil
}

func (d *Dispatcher) handleProgressCheck(args map[string]any) (any, error) {
	cfg, _ := loadJobsConfig()
	after := cfg.progressCheckAfter()
	if raw := strArg(args, "progress_check_after", ""); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed <= 0 {
			return nil, fmt.Errorf("a2a_rollcall progress_check_after 는 양의 시간이어야 합니다: %q", raw)
		}
		after = parsed
	}
	rc, msgs, err := d.CheckStaleProgress(time.Now(), after)
	if err != nil {
		return nil, err
	}
	if rc == nil {
		return map[string]any{"probed": 0, "messages": []board.Message{}}, nil
	}
	return summarizeRollcall(*rc, msgs), nil
}

func (d *Dispatcher) discoverRollcallTargets(initiator string, explicit []string) []board.RollcallTargetSpec {
	cards := agents.Cards()
	avail := map[string]string{}
	for _, c := range cards {
		avail[c.ID] = c.Availability
	}
	sessions, _ := d.Board.ListSessions(false)
	var specs []board.RollcallTargetSpec
	coveredAgent := map[string]bool{}
	for _, s := range sessions {
		if s.Agent == initiator || (len(explicit) > 0 && !slices.Contains(explicit, s.Agent)) {
			continue
		}
		specs = append(specs, board.RollcallTargetSpec{Agent: s.Agent, Session: s.Name, Availability: avail[s.Agent]})
		coveredAgent[s.Agent] = true
	}
	if len(explicit) > 0 {
		for _, id := range explicit {
			if id == initiator || coveredAgent[id] {
				continue
			}
			specs = append(specs, board.RollcallTargetSpec{Agent: id, Availability: avail[id]})
		}
		return specs
	}
	for _, c := range cards {
		if c.ID == initiator || coveredAgent[c.ID] {
			continue
		}
		specs = append(specs, board.RollcallTargetSpec{Agent: c.ID, Availability: c.Availability})
	}
	return specs
}

func (d *Dispatcher) activeCoordinatorOrUser() string {
	if lease, err := d.Board.GetCoordinator(); err == nil && lease != nil && board.CoordinatorStatus(lease, time.Now()) == "active" {
		return lease.Leader
	}
	return agents.User
}

func rollcallPrompt(spec board.RollcallTargetSpec) string {
	sessionLine := ""
	if spec.Session != "" {
		sessionLine = " (세션: " + spec.Session + ")"
	}
	return fmt.Sprintf("점호(%s%s): 지금 하는 일·막힌 것·남은 사용량·놀고 있는지·원래 일 미완 항목을 보고하라. "+
		"답은 reply_to 로 이어 #102 형식(EVIDENCE: / UNVERIFIED:)을 포함하라(#112).", spec.Agent, sessionLine)
}

func progressCheckPrompt(spec board.RollcallTargetSpec) string {
	return fmt.Sprintf("진척 확인(task %s): 보드 갱신이 오래 없어 stall_timeout 전에 직접 확인한다. "+
		"현재 결과 지점과 막힌 이유를 reply_to 로 이어 #102 형식(EVIDENCE: / UNVERIFIED:)으로 보고하라(#112).", spec.TaskID)
}

func buildRollcallReplyContent(args map[string]any) string {
	if content := strings.TrimSpace(strArg(args, "content", "")); content != "" {
		return content
	}
	state := strArg(args, "reported_state", "")
	if state == "" {
		return ""
	}
	b := &strings.Builder{}
	fmt.Fprintf(b, "상태: %s\n", state)
	if w := strArg(args, "current_work", ""); w != "" {
		fmt.Fprintf(b, "지금 하는 일: %s\n", w)
	}
	if bl := strArg(args, "blocker", ""); bl != "" {
		fmt.Fprintf(b, "막힌 것: %s\n", bl)
	} else {
		b.WriteString("막힌 것: 없음\n")
	}
	if q := strArg(args, "remaining_quota", ""); q != "" {
		fmt.Fprintf(b, "남은 사용량: %s\n", q)
	}
	if pending, _ := stringList(args["pending_items"]); len(pending) > 0 {
		fmt.Fprintf(b, "미완 항목: %s\n", strings.Join(pending, "; "))
	} else {
		b.WriteString("미완 항목: 없음\n")
	}
	b.WriteString("EVIDENCE: rollcall_state=" + state + "\nUNVERIFIED: 없음")
	return b.String()
}

func summarizeRollcall(rc board.Rollcall, msgs []board.Message) RollcallResult {
	res := RollcallResult{Rollcall: rc, Messages: msgs, NextActions: map[string]string{}}
	for _, t := range rc.Targets {
		label := targetLabel(t.Agent, t.Session)
		if t.Status == board.RollcallUnresponsive {
			res.UnresponsiveCount++
		}
		if t.Mismatch {
			res.MismatchCount++
		}
		if t.RecommendedAction != "" {
			res.NextActions[label] = t.RecommendedAction
		}
		if t.ReportedState == "idle" && t.RecommendedAction == "assign_work" {
			res.IdleReady = append(res.IdleReady, label)
		}
		if t.ReportedState == "blocked" {
			res.BlockedTargets = append(res.BlockedTargets, label)
		}
	}
	return res
}

func targetLabel(agent, session string) string {
	if session != "" {
		return agent + "/" + session
	}
	return agent
}
