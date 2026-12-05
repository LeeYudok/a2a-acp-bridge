package dispatch

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

func (d *Dispatcher) executeHandoffTransfer(ctx context.Context, r *jobRun, job board.TaskJob, res jobTurn, rec board.HandoffRecord) turnOutcome {
	if accountQuotaExhausted(rec, r.sessionPolicy) {
		until := float64(time.Now().Add(quotaCooldown).UnixNano()) / 1e9
		if rec.Usage != nil && rec.Usage.AccountResetsAt > float64(time.Now().UnixNano())/1e9 {
			until = rec.Usage.AccountResetsAt
		}
		_ = d.Board.SetCooldown(rec.FromAgent, until)
	}
	if rec.Status == board.HandoffAccepted && rec.ToAgent != "" {
		return d.finalizeAcceptedHandoff(ctx, r, job, res, rec)
	}
	eligible, skipped := d.filterHandoffCandidates(rec, job, r.sessionPolicy)
	if len(skipped) > 0 {
		if updated, err := d.Board.UpdateJobHandoff(r.t.taskID, runnerID, rec.ID, func(_ *board.Task, h *board.HandoffRecord) error {
			for _, s := range skipped {
				h.SkippedCandidates = appendUnique(h.SkippedCandidates, s)
			}
			return nil
		}); err == nil {
			rec = updated
		}
	}
	for _, cand := range eligible {
		msg, err := d.Board.PostSyncMessage(rec.FromAgent, cand, formatHandoffMarkdown(rec), r.t.taskID)
		if err != nil {
			continue
		}
		rec, err = d.Board.RecordHandoffOffer(r.t.taskID, rec.ID, cand, msg.MessageID)
		if err != nil {
			if errors.Is(err, board.ErrHandoffClosed) || errors.Is(err, board.ErrHandoffStale) {
				return turnOutcome{done: true, out: agyResult(r.agentID, r.t, res, err.Error())}
			}
			continue
		}
		accepted, ackReason := d.checkHandoffAcceptance(ctx, HandoffOffer{
			TaskID: r.t.taskID, HandoffID: rec.ID, FromAgent: rec.FromAgent,
			Candidate: cand, MessageID: msg.MessageID, Record: rec,
		})
		rec, err = d.Board.RespondJobHandoff(r.t.taskID, rec.ID, cand, accepted, ackReason)
		if err != nil {
			if errors.Is(err, board.ErrHandoffClosed) || errors.Is(err, board.ErrHandoffStale) {
				return turnOutcome{done: true, out: agyResult(r.agentID, r.t, res, err.Error())}
			}
			continue
		}
		if accepted {
			return d.finalizeAcceptedHandoff(ctx, r, job, res, rec)
		}
	}
	return d.handleNoHandoffCandidate(r, res, rec)
}

func (d *Dispatcher) filterHandoffCandidates(rec board.HandoffRecord, job board.TaskJob, policy *jobsConfig) (eligible, skipped []string) {
	fromCard, hasFrom := agents.Find(rec.FromAgent)
	fromGroup := rec.FromAgent
	if hasFrom {
		fromGroup = agents.QuotaGroupOf(fromCard)
	}
	accountExhausted := accountQuotaExhausted(rec, policy)
	declined := declinedCandidates(rec.Attempts)
	var coordFirst, others []string
	for _, cand := range job.Fallback {
		if cand == "" || cand == rec.FromAgent {
			continue
		}
		if declined[cand] {
			continue
		}
		reason, capCoord := d.checkCandidateEligibility(cand, fromGroup, accountExhausted, job)
		if reason != "" {
			skipped = append(skipped, cand+": "+reason)
			continue
		}
		if rec.WasCoordinator && capCoord {
			coordFirst = append(coordFirst, cand)
		} else {
			others = append(others, cand)
		}
	}
	return append(coordFirst, others...), skipped
}

func (d *Dispatcher) checkCandidateEligibility(cand, fromGroup string, accountExhausted bool, job board.TaskJob) (skipReason string, coordCapable bool) {
	if d.Board.CooldownUntil(cand) > 0 {
		return "사용량 한도 대기 중", false
	}
	card, ok := agents.Find(cand)
	if ok {
		switch card.Availability {
		case "unavailable":
			return "가용 불가(unavailable)", false
		case "limited":
			return "한도 여유 없음(limited)", false
		}
		if accountExhausted && agents.QuotaGroupOf(card) == fromGroup {
			return fmt.Sprintf("같은 한도 공유(%s)", fromGroup), false
		}
		coordCapable = card.CoordinatorCapable
	}
	if _, _, err := d.backendFor(cand, job); err != nil {
		return "실행 불가(" + err.Error() + ")", false
	}
	return "", coordCapable
}

func (d *Dispatcher) checkHandoffAcceptance(ctx context.Context, offer HandoffOffer) (bool, string) {
	if d.HandoffAcceptor != nil {
		return d.HandoffAcceptor(ctx, offer)
	}
	return true, "인수 확인"
}

func (d *Dispatcher) finalizeAcceptedHandoff(ctx context.Context, r *jobRun, job board.TaskJob, res jobTurn, rec board.HandoffRecord) turnOutcome {
	cand := rec.ToAgent
	nextJob := job
	nextJob.ReadOnly = readOnlyJob(job)
	nextJob.Mode, nextJob.Model = "", ""
	backend, mode, err := d.backendFor(cand, nextJob)
	if err != nil {
		return d.handleNoHandoffCandidate(r, res, rec)
	}
	if rec.WasCoordinator {
		d.transferCoordinatorForHandoff(ctx, &rec, cand)
	}
	remainingFB := removeAgent(job.Fallback, cand)
	summary := fmt.Sprintf("사전 인계(%s): %s", rec.TriggerMetric, rec.TriggerReason)
	_, err = d.Board.CompleteJobHandoff(r.t.taskID, runnerID, rec.ID, func(t *board.Task, h *board.HandoffRecord) {
		h.LeaseHandedOff, h.ConfirmedLeader, h.ConfirmedTerm = rec.LeaseHandedOff, rec.ConfirmedLeader, rec.ConfirmedTerm
		h.LeaseError, h.NotifiedParticipants = rec.LeaseError, rec.NotifiedParticipants
		t.Assignee, t.SessionRef = cand, ""
		t.Job.Agent, t.Job.Fallback = cand, remainingFB
		t.Job.Attempts, t.Job.VerifyRuns, t.Job.Phase = 0, 0, board.JobRunning
		t.Job.Settlement = nil
		t.Job.Mode, t.Job.Model, t.Job.SessionName, t.Job.ReadOnly = "", "", "", nextJob.ReadOnly
		if _, isACP := backend.(acpBackend); isACP {
			t.Job.Mode = mode
		}
		t.Job.Handoffs = append(t.Job.Handoffs, rec.FromAgent+"→"+cand+": "+summary)
		t.Job.LastError = "사전 인계: " + rec.FromAgent + "→" + cand + ": " + summary
		t.State = "working"
	})
	if err != nil {
		return turnOutcome{done: true, out: agyResult(r.agentID, r.t, res, err.Error())}
	}
	r.agentID, r.backend = cand, backend
	r.configureSessionPool()
	r.t.sid, r.t.sessionName, r.t.mode, r.t.model = "", "", mode, ""
	r.prompt = handoffResumePrompt(r.t.prompt, rec)
	r.strict, r.verifyFirst, r.switched = false, false, true
	return turnOutcome{}
}

func (d *Dispatcher) transferCoordinatorForHandoff(ctx context.Context, rec *board.HandoffRecord, cand string) {
	reason := fmt.Sprintf("사전 한도 인계(%s): %s -> %s (task %s)", rec.TriggerMetric, rec.FromAgent, cand, rec.TaskID)
	if _, err := d.Board.HandoffCoordinator(rec.FromAgent, cand, rec.ExpectedTerm, reason, board.DefaultLeaseTTL); err != nil {
		rec.LeaseHandedOff = false
		rec.LeaseError = err.Error()
		if cur, gerr := d.Board.GetCoordinator(); gerr == nil && cur != nil {
			rec.ConfirmedLeader, rec.ConfirmedTerm = cur.Leader, cur.Term
		}
		return
	}
	raw, err := d.callCoordinatorLease(ctx, map[string]any{"action": "status"})
	if err != nil {
		rec.LeaseError = "coord status 확인 실패: " + err.Error()
		return
	}
	statusMap, _ := raw.(map[string]any)
	lease, _ := statusMap["coordinator"].(*board.CoordinatorLease)
	statusStr, _ := statusMap["status"].(string)
	if lease == nil || lease.Leader != cand || lease.Term != rec.ExpectedTerm+1 || statusStr != "active" {
		rec.LeaseError = fmt.Sprintf("coord status 재확인 불일치(status=%s, leader=%v, term=%v)", statusStr, lease, rec.ExpectedTerm+1)
		if lease != nil {
			rec.ConfirmedLeader, rec.ConfirmedTerm = lease.Leader, lease.Term
		}
		return
	}
	rec.LeaseHandedOff = true
	rec.ConfirmedLeader = lease.Leader
	rec.ConfirmedTerm = lease.Term
	rec.NotifiedParticipants = d.announceCoordinatorHandoff(*rec, *lease)
}

func (d *Dispatcher) announceCoordinatorHandoff(rec board.HandoffRecord, lease board.CoordinatorLease) []string {
	recipients := collectParticipants(lease.ActiveAgents, rec.FromAgent, lease.Leader)
	body := fmt.Sprintf("지휘권 인계 완료(coord status 확인됨): %s → %s (term=%d, task=%s, handoff=%s)\nEVIDENCE: coord_status leader=%s term=%d task=%s",
		rec.FromAgent, lease.Leader, lease.Term, rec.TaskID, rec.ID, lease.Leader, lease.Term, rec.TaskID)
	notified := make([]string, 0, len(recipients))
	for _, to := range recipients {
		if _, err := d.Board.PostSyncMessage(lease.Leader, to, body, rec.TaskID); err == nil {
			notified = append(notified, to)
		}
	}
	return notified
}

func collectParticipants(active []string, from, newLeader string) []string {
	seen := map[string]bool{newLeader: true, agents.User: true, "": true}
	var out []string
	add := func(id string) {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	add(from)
	for _, id := range active {
		add(id)
	}
	for _, id := range agents.IDs() {
		add(id)
	}
	return out
}

func (d *Dispatcher) handleNoHandoffCandidate(r *jobRun, res jobTurn, rec board.HandoffRecord) turnOutcome {
	reason := fmt.Sprintf("사전 인계 후보 없음(%s): 기록 보존 후 사용자 알림(handoff=%s)", rec.TriggerReason, rec.ID)
	task, err := d.Board.FailJobHandoffNoCandidate(r.t.taskID, runnerID, rec.ID, reason)
	out := agyResult(r.agentID, r.t, res, "")
	out.StopReason = "handoff_no_candidate"
	if err != nil {
		out.BoardWarning = err.Error()
		return turnOutcome{done: true, out: out}
	}
	userMsg := "인계 가능한 후보가 없어 핸드오프 기록과 체크포인트를 보존했습니다.\n\n" + formatHandoffMarkdown(rec)
	_, _ = d.Board.PostSyncMessage(rec.FromAgent, agents.User, userMsg, r.t.taskID)
	d.notifyTask(r.sessionPolicy, task, "input-required", reason)
	return turnOutcome{done: true, out: out}
}

func accountQuotaExhausted(rec board.HandoffRecord, policy *jobsConfig) bool {
	if rec.TriggerMetric == "account" {
		return true
	}
	if rec.Usage == nil {
		return false
	}
	var cfg jobsConfig
	if policy != nil {
		cfg = *policy
	}
	trig, _ := checkAccountThreshold(rec.Usage, cfg.accountUsedThreshold())
	return trig
}

func declinedCandidates(attempts []board.HandoffAttempt) map[string]bool {
	out := map[string]bool{}
	for _, a := range attempts {
		if !a.Accepted {
			out[a.Candidate] = true
		}
	}
	return out
}

func removeAgent(list []string, target string) []string {
	var out []string
	for _, id := range list {
		if id != target {
			out = append(out, id)
		}
	}
	return out
}
