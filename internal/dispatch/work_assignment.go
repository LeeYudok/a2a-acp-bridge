package dispatch

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/notify"
)

// WorkRequestResult 는 a2a_request_work 요청 응답이다(#112).
type WorkRequestResult struct {
	Request        board.WorkRequest `json:"request"`
	Message        board.Message     `json:"message"`
	PriorityAction string            `json:"priority_action"`
	Warnings       []string          `json:"warnings,omitempty"`
}

// WorkRequestSweepResult 는 미응답 일 요청 점검·에스컬레이션 결과다.
type WorkRequestSweepResult struct {
	Unanswered []board.WorkRequest `json:"unanswered"`
	Escalated  []string            `json:"escalated"`
}

func (d *Dispatcher) callRequestWork(ctx context.Context, args map[string]any) (any, error) {
	action := strArg(args, "action", "request")
	switch action {
	case "request":
		return d.handleRequestWork(ctx, args)
	case "status":
		list, err := d.Board.ListWorkRequests(strArg(args, "status_filter", ""), 20)
		if err != nil {
			return nil, err
		}
		policy, _ := d.Board.GetClaimPolicy()
		return map[string]any{"work_requests": list, "claim_policy": policy}, nil
	case "check_timeouts":
		return d.SweepWorkRequests(time.Now())
	case "claim":
		return d.handleClaimWork(ctx, args)
	case "forbid":
		return d.handleForbidClaim(ctx, args)
	default:
		return nil, fmt.Errorf("a2a_request_work: 알 수 없는 action %q (request|status|check_timeouts|claim|forbid)", action)
	}
}

func (d *Dispatcher) handleRequestWork(ctx context.Context, args map[string]any) (WorkRequestResult, error) {
	cfg, cfgErr := loadJobsConfig()
	var warnings []string
	if cfgErr != nil {
		warnings = append(warnings, "jobs.json 읽기 실패로 기본 제한 시간(3m)을 씁니다: "+cfgErr.Error())
	}
	from := d.caller(args)
	if actor := d.PrivilegedActor(ctx); actor != "" {
		from = actor
	}
	to := strArg(args, "to_agent", "")
	if to == "" {
		to = d.resolveWorkRequestTarget(from)
	}
	caps, err := stringList(args["capabilities"])
	if err != nil {
		return WorkRequestResult{}, fmt.Errorf("a2a_request_work capabilities: %w", err)
	}
	pending, err := stringList(args["pending_items"])
	if err != nil {
		return WorkRequestResult{}, fmt.Errorf("a2a_request_work pending_items: %w", err)
	}
	activeTasks := -1
	if v, ok := args["active_tasks"]; ok && v != nil {
		n, err := poolInt(v, "active_tasks")
		if err != nil || n < 0 {
			return WorkRequestResult{}, fmt.Errorf("a2a_request_work active_tasks 는 0 이상 정수여야 합니다")
		}
		activeTasks = n
	}
	timeout := cfg.workResponseTimeout()
	if raw := strArg(args, "response_timeout", ""); raw != "" {
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed <= 0 {
			return WorkRequestResult{}, fmt.Errorf("a2a_request_work response_timeout 은 양의 시간이어야 합니다: %q", raw)
		}
		timeout = parsed
	}
	wr, msg, err := d.Board.RecordWorkRequest(ctx, board.WorkRequest{
		FromAgent:      from,
		ToAgent:        to,
		Session:        strArg(args, "session", ""),
		Capabilities:   caps,
		RemainingQuota: strArg(args, "remaining_quota", ""),
		ActiveTasks:    activeTasks,
		PendingItems:   pending,
	}, strArg(args, "note", ""), timeout)
	if err != nil {
		return WorkRequestResult{}, fmt.Errorf("a2a_request_work: %w", err)
	}
	action := "wait_for_coordinator"
	if wr.HasPendingOriginal {
		action = "finish_original_work"
		warnings = append(warnings, "원래 작업에 미완 항목이 남아 있습니다. 새 일보다 먼저 끝내세요: "+strings.Join(wr.PendingItems, ", "))
	}
	return WorkRequestResult{Request: wr, Message: msg, PriorityAction: action, Warnings: warnings}, nil
}

func (d *Dispatcher) handleForbidClaim(ctx context.Context, args map[string]any) (board.ClaimPolicy, error) {
	actor := d.PrivilegedActor(ctx)
	if actor == "" {
		actor = d.caller(args)
	}
	if err := d.requireCoordinatorOrOperator(actor); err != nil {
		return board.ClaimPolicy{}, fmt.Errorf("a2a_request_work forbid: %w", err)
	}
	issues, err := intList(args["forbidden_issues"])
	if err != nil {
		return board.ClaimPolicy{}, fmt.Errorf("a2a_request_work forbidden_issues: %w", err)
	}
	scopes, err := stringList(args["forbidden_scopes"])
	if err != nil {
		return board.ClaimPolicy{}, fmt.Errorf("a2a_request_work forbidden_scopes: %w", err)
	}
	return d.Board.SetClaimPolicy(board.ClaimPolicy{
		ForbiddenIssues: issues,
		ForbiddenScopes: scopes,
		UpdatedBy:       actor,
	})
}

func (d *Dispatcher) requireCoordinatorOrOperator(actor string) error {
	if actor == board.OperatorAgent {
		return nil
	}
	lease, err := d.Board.GetCoordinator()
	if err != nil {
		return err
	}
	if lease != nil && lease.Leader == actor && board.CoordinatorStatus(lease, time.Now()) == "active" {
		return nil
	}
	return fmt.Errorf("현재 활성 지휘자 또는 운영자만 자율 집기 금지 범위를 설정할 수 있습니다(호출자: %s)", actor)
}

// SweepWorkRequests 는 응답 기한(기본 3분)이 지난 request_work 를 unanswered 로 표시하고 부지휘자·사용자에게 알린다(#112).
func (d *Dispatcher) SweepWorkRequests(now time.Time) (WorkRequestSweepResult, error) {
	out := WorkRequestSweepResult{Unanswered: []board.WorkRequest{}, Escalated: []string{}}
	expired, err := d.Board.ExpireWorkRequests(now)
	if err != nil || len(expired) == 0 {
		return out, err
	}
	out.Unanswered = expired
	cfg, _ := loadJobsConfig()
	deputy := d.resolveDeputyAgent(cfg)
	for _, wr := range expired {
		summary := fmt.Sprintf("request_work 미응답(%s): %s → %s (세션 %s, 마감 경과)", wr.RequestID, wr.FromAgent, wr.ToAgent, wr.Session)
		recipients := []string{agents.User}
		if deputy != "" && deputy != wr.FromAgent && deputy != wr.ToAgent && !slices.Contains(recipients, deputy) {
			recipients = append([]string{deputy}, recipients...)
		}
		for _, rcpt := range recipients {
			_, _ = d.Board.SendMessage(wr.FromAgent, rcpt, summary+" — 부지휘자/사용자 확인 및 배정 필요(#112)", "sync", wr.TaskID)
			out.Escalated = append(out.Escalated, wr.RequestID+"->"+rcpt)
		}
		_ = d.Board.MarkWorkRequestEscalated(wr.RequestID, now)
		d.sendJobNotify(&cfg, notify.Event{
			TaskID:  wr.TaskID,
			Agent:   wr.FromAgent,
			State:   notify.StateInputRequired,
			Cwd:     d.DefaultCwd,
			Summary: summary,
		})
	}
	return out, nil
}

// autoRequestWorkOnComplete 는 위임 작업이 completed 로 끝나고 남은 진행 작업이 없을 때 자동으로 request_work 를 보낸다(#112).
func (d *Dispatcher) autoRequestWorkOnComplete(policy *jobsConfig, agentID, session, cwd string) {
	if policy == nil || !policy.autoRequestWork() || agentID == "" || agentID == agents.User {
		return
	}
	snap, err := d.Board.Snapshot()
	if err != nil {
		return
	}
	for _, t := range snap.Tasks {
		if t.Assignee == agentID && t.State == "working" {
			return
		}
	}
	if hasOpenWorkRequest(snap.WorkRequests, agentID, session) {
		return
	}
	to := d.resolveWorkRequestTarget(agentID)
	_, _, _ = d.Board.RecordWorkRequest(context.Background(), board.WorkRequest{
		FromAgent:    agentID,
		ToAgent:      to,
		Session:      session,
		Capabilities: capabilitiesForAgent(agentID),
		ActiveTasks:  0,
	}, "작업 완료 후 자동 일 요청(#112)", policy.workResponseTimeout())
}

func (d *Dispatcher) resolveWorkRequestTarget(from string) string {
	if lease, err := d.Board.GetCoordinator(); err == nil && lease != nil &&
		board.CoordinatorStatus(lease, time.Now()) == "active" && lease.Leader != "" && lease.Leader != from {
		return lease.Leader
	}
	for _, c := range agents.Cards() {
		if c.CoordinatorCapable && c.ID != from {
			return c.ID
		}
	}
	if from != "claude" {
		return "claude"
	}
	return agents.User
}

func (d *Dispatcher) resolveDeputyAgent(cfg jobsConfig) string {
	if dep := strings.TrimSpace(cfg.deputyAgent()); dep != "" {
		return dep
	}
	leader := ""
	if lease, err := d.Board.GetCoordinator(); err == nil && lease != nil {
		leader = lease.Leader
	}
	for _, c := range agents.Cards() {
		if c.CoordinatorCapable && c.ID != leader {
			return c.ID
		}
	}
	return ""
}

func capabilitiesForAgent(agentID string) []string {
	card, ok := agents.Find(agentID)
	if !ok || len(card.Skills) == 0 {
		return []string{"구현", "리뷰", "조사"}
	}
	out := make([]string, 0, len(card.Skills))
	for _, s := range card.Skills {
		out = append(out, s.Name)
	}
	return out
}

func hasOpenWorkRequest(list []board.WorkRequest, agentID, session string) bool {
	for i := len(list) - 1; i >= 0; i-- {
		wr := list[i]
		if wr.FromAgent == agentID && wr.Session == session &&
			(wr.Status == board.WorkRequestPending || wr.Status == board.WorkRequestUnanswered) {
			return true
		}
	}
	return false
}

func intList(v any) ([]int, error) {
	if v == nil {
		return nil, nil
	}
	var out []int
	switch x := v.(type) {
	case []int:
		return slices.Clone(x), nil
	case []any:
		for _, item := range x {
			n, err := poolInt(item, "forbidden_issues")
			if err != nil || n <= 0 {
				return nil, fmt.Errorf("양의 이슈 번호 목록이어야 합니다")
			}
			out = append(out, n)
		}
	default:
		return nil, fmt.Errorf("정수 목록이어야 합니다")
	}
	return out, nil
}
