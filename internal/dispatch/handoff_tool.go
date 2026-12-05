package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

func handoffTool() ToolSchema {
	return ToolSchema{
		Name:        "a2a_handoff",
		Description: "한도 도달 전 작업 및 지휘권 사전 인계(status | initiate | respond)를 처리합니다(#106). initiate 는 상태·체크포인트를 저장하고 후보에게 제안하며, respond 는 후보의 수락·거절을 기록하고 현 지휘자면 expected_term 으로 리스를 인계합니다.",
		InputSchema: objectSchema(map[string]any{
			"action":         enumProp([]string{"status", "initiate", "respond"}),
			"task_id":        strProp("대상 태스크 ID"),
			"handoff_id":     strProp("인계 ID (respond 시 필수)"),
			"from_agent":     fromProp(),
			"agent_id":       strProp("응답하는 후보 에이전트 ID (respond 전용)"),
			"to_agent":       strProp("우선 제안할 후보 에이전트 ID (initiate 선택)"),
			"candidates":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "후보 에이전트 목록 (생략 시 작업 fallback 사용)"},
			"trigger_metric": enumProp([]string{"context", "account", "manual"}),
			"reason":         strProp("인계 또는 응답 사유"),
			"issue":          strProp("작업 이슈 (예: #106)"),
			"completed":      strProp("완료 내용 요약"),
			"remaining":      strProp("남은 작업 요약"),
			"pr":             strProp("관련 PR 번호 또는 URL"),
			"verify_result":  strProp("검증 결과 요약"),
			"next_command":   strProp("다음 담당자가 실행할 명령"),
			"evidence":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"unverified":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"accept":         map[string]any{"type": "boolean", "description": "인수 수락 여부 (respond 전용)"},
			"wait_for_ack":   map[string]any{"type": "boolean", "description": "true 면 후보에게 제안만 남기고 respond 응답을 기다린다"},
		}, "action", "task_id"),
	}
}

func (d *Dispatcher) callHandoff(ctx context.Context, args map[string]any) (any, error) {
	action := strArg(args, "action", "status")
	taskID := strArg(args, "task_id", "")
	if taskID == "" {
		return nil, fmt.Errorf("a2a_handoff: task_id 인자가 필요합니다")
	}
	switch action {
	case "status":
		return d.handoffStatus(taskID)
	case "initiate":
		return d.handoffInitiate(ctx, taskID, args)
	case "respond":
		return d.handoffRespond(ctx, taskID, args)
	default:
		return nil, fmt.Errorf("a2a_handoff: 알 수 없는 action %q (status|initiate|respond)", action)
	}
}

func (d *Dispatcher) handoffStatus(taskID string) (any, error) {
	task, err := d.Board.GetTask(taskID)
	if err != nil {
		return nil, err
	}
	res := map[string]any{
		"task_id":  task.TaskID,
		"state":    task.State,
		"assignee": task.Assignee,
	}
	if task.Job != nil {
		res["phase"] = task.Job.Phase
		res["usage"] = task.Job.Usage
		res["handoff"] = task.Job.Handoff
		res["handoff_history"] = task.Job.HandoffHistory
	}
	return res, nil
}

func (d *Dispatcher) handoffInitiate(ctx context.Context, taskID string, args map[string]any) (any, error) {
	task, err := d.Board.GetTask(taskID)
	if err != nil {
		return nil, err
	}
	if task.Job == nil {
		return nil, fmt.Errorf("%s: %w", taskID, board.ErrNoJob)
	}
	from := strArg(args, "from_agent", task.Job.Agent)
	if from == "" {
		from = d.caller(args)
	}
	metric := strArg(args, "trigger_metric", "manual")
	reason := strArg(args, "reason", "사전 한도 인계 요청")
	initial := d.buildHandoffRecord(ctx, taskID, from, *task.Job, jobTurn{}, metric, reason)
	applyHandoffArgOverrides(&initial, args)
	initial.NoteCaptured = true

	rec, reused, err := d.Board.BeginJobHandoff(taskID, "", initial)
	if err != nil {
		return nil, err
	}
	if reused && rec.Status == board.HandoffOffered {
		return map[string]any{"handoff": rec, "reused": true}, nil
	}
	job := *task.Job
	if cands := handoffArgCandidates(args); len(cands) > 0 {
		job.Fallback = cands
	}
	cfg, _ := loadJobsConfig()
	if accountQuotaExhausted(rec, &cfg) {
		_ = d.Board.SetCooldown(rec.FromAgent, float64(time.Now().Add(quotaCooldown).UnixNano())/1e9)
	}
	eligible, skipped := d.filterHandoffCandidates(rec, job, &cfg)
	if len(skipped) > 0 {
		if updated, uerr := d.Board.UpdateJobHandoff(taskID, "", rec.ID, func(_ *board.Task, h *board.HandoffRecord) error {
			for _, s := range skipped {
				h.SkippedCandidates = appendUnique(h.SkippedCandidates, s)
			}
			return nil
		}); uerr == nil {
			rec = updated
		}
	}
	if len(eligible) == 0 {
		return d.failManualHandoffNoCandidate(taskID, rec, &cfg)
	}
	if boolArg(args, "wait_for_ack", false) {
		cand := eligible[0]
		msg, serr := d.Board.PostSyncMessage(rec.FromAgent, cand, formatHandoffMarkdown(rec), taskID)
		if serr != nil {
			return nil, serr
		}
		rec, err = d.Board.RecordHandoffOffer(taskID, rec.ID, cand, msg.MessageID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"handoff": rec, "message_id": msg.MessageID, "reused": reused}, nil
	}
	return d.offerAndFinalizeManualHandoff(ctx, taskID, job, rec, eligible, &cfg)
}

func (d *Dispatcher) offerAndFinalizeManualHandoff(ctx context.Context, taskID string, job board.TaskJob, rec board.HandoffRecord, eligible []string, cfg *jobsConfig) (any, error) {
	for _, cand := range eligible {
		msg, err := d.Board.PostSyncMessage(rec.FromAgent, cand, formatHandoffMarkdown(rec), taskID)
		if err != nil {
			continue
		}
		rec, err = d.Board.RecordHandoffOffer(taskID, rec.ID, cand, msg.MessageID)
		if err != nil {
			return nil, err
		}
		accepted, ackReason := d.checkHandoffAcceptance(ctx, HandoffOffer{
			TaskID: taskID, HandoffID: rec.ID, FromAgent: rec.FromAgent,
			Candidate: cand, MessageID: msg.MessageID, Record: rec,
		})
		rec, err = d.Board.RespondJobHandoff(taskID, rec.ID, cand, accepted, ackReason)
		if err != nil {
			return nil, err
		}
		if accepted {
			task, ferr := d.finalizeManualAcceptedHandoff(ctx, taskID, job, rec)
			if ferr != nil {
				return nil, ferr
			}
			return map[string]any{"handoff": task.Job.Handoff, "task": task}, nil
		}
	}
	return d.failManualHandoffNoCandidate(taskID, rec, cfg)
}

func (d *Dispatcher) handoffRespond(ctx context.Context, taskID string, args map[string]any) (any, error) {
	handoffID := strArg(args, "handoff_id", "")
	if handoffID == "" {
		return nil, fmt.Errorf("a2a_handoff respond: handoff_id 인자가 필요합니다")
	}
	agentID := strArg(args, "agent_id", "")
	if agentID == "" {
		agentID = d.caller(args)
	}
	if agentID == "" || agentID == agents.User {
		return nil, fmt.Errorf("a2a_handoff respond: 식별된 agent_id 가 필요합니다")
	}
	accept := boolArg(args, "accept", false)
	reason := strArg(args, "reason", "")
	rec, err := d.Board.RespondJobHandoff(taskID, handoffID, agentID, accept, reason)
	if err != nil {
		return nil, err
	}
	if !accept {
		return map[string]any{"handoff": rec, "accepted": false}, nil
	}
	task, err := d.Board.GetTask(taskID)
	if err != nil || task.Job == nil {
		return nil, fmt.Errorf("%s: 작업 조회 실패: %w", taskID, errors.Join(err, board.ErrNoJob))
	}
	completed, err := d.finalizeManualAcceptedHandoff(ctx, taskID, *task.Job, rec)
	if err != nil {
		return nil, err
	}
	return map[string]any{"handoff": completed.Job.Handoff, "task": completed, "accepted": true}, nil
}

func (d *Dispatcher) finalizeManualAcceptedHandoff(ctx context.Context, taskID string, job board.TaskJob, rec board.HandoffRecord) (board.Task, error) {
	cand := rec.ToAgent
	if rec.WasCoordinator {
		d.transferCoordinatorForHandoff(ctx, &rec, cand)
	}
	summary := fmt.Sprintf("사전 인계(%s): %s", rec.TriggerMetric, rec.TriggerReason)
	return d.Board.CompleteJobHandoff(taskID, "", rec.ID, func(t *board.Task, h *board.HandoffRecord) {
		h.LeaseHandedOff, h.ConfirmedLeader, h.ConfirmedTerm = rec.LeaseHandedOff, rec.ConfirmedLeader, rec.ConfirmedTerm
		h.LeaseError, h.NotifiedParticipants = rec.LeaseError, rec.NotifiedParticipants
		t.Assignee, t.SessionRef = cand, ""
		t.Job.Agent, t.Job.Fallback = cand, removeAgent(job.Fallback, cand)
		t.Job.Phase = board.JobRunning
		t.Job.Handoffs = append(t.Job.Handoffs, rec.FromAgent+"→"+cand+": "+summary)
		t.Job.LastError = "사전 인계: " + rec.FromAgent + "→" + cand + ": " + summary
		t.State = "working"
	})
}

func (d *Dispatcher) failManualHandoffNoCandidate(taskID string, rec board.HandoffRecord, cfg *jobsConfig) (any, error) {
	reason := fmt.Sprintf("사전 인계 후보 없음(%s): 기록 보존 후 사용자 알림(handoff=%s)", rec.TriggerReason, rec.ID)
	task, err := d.Board.FailJobHandoffNoCandidate(taskID, "", rec.ID, reason)
	if err != nil {
		return nil, err
	}
	_, _ = d.Board.PostSyncMessage(rec.FromAgent, agents.User, "인계 가능한 후보가 없어 핸드오프 기록을 보존했습니다.\n\n"+formatHandoffMarkdown(rec), taskID)
	d.notifyTask(cfg, task, "input-required", reason)
	return map[string]any{"handoff": task.Job.Handoff, "task": task}, nil
}

func applyHandoffArgOverrides(rec *board.HandoffRecord, args map[string]any) {
	setStr := func(dst *string, key string) {
		if v := strings.TrimSpace(strArg(args, key, "")); v != "" {
			*dst = v
		}
	}
	setStr(&rec.Issue, "issue")
	setStr(&rec.Completed, "completed")
	setStr(&rec.Remaining, "remaining")
	setStr(&rec.PR, "pr")
	setStr(&rec.VerifyResult, "verify_result")
	setStr(&rec.NextCommand, "next_command")
	for _, e := range strSliceArg(args, "evidence") {
		rec.Evidence = appendUnique(rec.Evidence, e)
	}
	for _, u := range strSliceArg(args, "unverified") {
		rec.Unverified = appendUnique(rec.Unverified, u)
	}
}

func handoffArgCandidates(args map[string]any) []string {
	var out []string
	if to := strings.TrimSpace(strArg(args, "to_agent", "")); to != "" {
		out = append(out, to)
	}
	for _, c := range strSliceArg(args, "candidates") {
		out = appendUnique(out, c)
	}
	return out
}
