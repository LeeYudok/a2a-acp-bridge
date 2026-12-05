package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

const handoffCaptureTimeout = 45 * time.Second

// HandoffOffer describes a candidate handoff proposal delivered for acceptance confirmation (#106).
type HandoffOffer struct {
	TaskID    string
	HandoffID string
	FromAgent string
	Candidate string
	MessageID string
	Record    board.HandoffRecord
}

// evaluatePreemptiveThreshold checks observable usage metrics against jobs.json thresholds.
// Unknown metrics never trigger; a single known metric crossing its threshold is sufficient.
func evaluatePreemptiveThreshold(usage *board.UsageMetrics, policy *jobsConfig) (string, string, bool) {
	if usage == nil {
		return "", "", false
	}
	var cfg jobsConfig
	if policy != nil {
		cfg = *policy
	}
	ctxTrig, ctxMsg := checkContextThreshold(usage, cfg.contextRemainingThreshold())
	accTrig, accMsg := checkAccountThreshold(usage, cfg.accountUsedThreshold())
	switch {
	case accTrig && ctxTrig:
		return "account", accMsg + "; " + ctxMsg, true
	case accTrig:
		return "account", accMsg, true
	case ctxTrig:
		return "context", ctxMsg, true
	default:
		return "", "", false
	}
}

func checkContextThreshold(u *board.UsageMetrics, remLimit float64) (bool, string) {
	if u.ContextStatus != board.MetricKnown || u.ContextRemainingPercent == nil {
		return false, ""
	}
	rem := *u.ContextRemainingPercent
	if rem > remLimit {
		return false, ""
	}
	return true, fmt.Sprintf("컨텍스트 잔량 임계값 도달(잔량 %.1f%% <= %.1f%%)", rem, remLimit)
}

func checkAccountThreshold(u *board.UsageMetrics, usedLimit float64) (bool, string) {
	if u.AccountStatus != board.MetricKnown || u.AccountUsedPercent == nil {
		return false, ""
	}
	used := *u.AccountUsedPercent
	if used < usedLimit {
		return false, ""
	}
	return true, fmt.Sprintf("계정 사용 한도 임계값 도달(사용 %.1f%% >= %.1f%%)", used, usedLimit)
}

func (d *Dispatcher) recordTurnUsage(taskID string, usage *board.UsageMetrics) {
	if usage == nil {
		return
	}
	_, _ = d.Board.UpdateOwnedJob(taskID, runnerID, func(t *board.Task) error {
		cp := *usage
		t.Job.Usage = &cp
		return nil
	})
}

// preemptiveHandoff starts or reuses a durable handoff before a hard limit error occurs.
func (d *Dispatcher) preemptiveHandoff(ctx context.Context, r *jobRun, job board.TaskJob, res jobTurn, metric, reason string) turnOutcome {
	initial := d.buildHandoffRecord(ctx, r.t.taskID, r.agentID, job, res, metric, reason)
	rec, _, err := d.Board.BeginJobHandoff(r.t.taskID, runnerID, initial)
	if err != nil {
		if errors.Is(err, board.ErrHandoffDuplicate) {
			return turnOutcome{done: true, out: agyResult(r.agentID, r.t, res, err.Error())}
		}
		return turnOutcome{done: true, out: agyResult(r.agentID, r.t, res, err.Error()), err: err}
	}
	return d.runHandoff(ctx, r, job, res, rec)
}

// runHandoff completes a preparing/offered/accepted handoff, including after crash recovery.
func (d *Dispatcher) runHandoff(ctx context.Context, r *jobRun, job board.TaskJob, res jobTurn, rec board.HandoffRecord) turnOutcome {
	if !rec.NoteCaptured {
		d.captureSenderHandoffNote(ctx, r, job, &rec)
	}
	if rec.CheckpointCommit == "" {
		d.refreshGitCheckpoint(ctx, r.t.taskID, job.Cwd, &rec)
	}
	d.attachHandoffNote(r.t.taskID, job, &rec)
	return d.executeHandoffTransfer(ctx, r, job, res, rec)
}

func (d *Dispatcher) buildHandoffRecord(ctx context.Context, taskID, fromAgent string, job board.TaskJob, res jobTurn, metric, reason string) board.HandoffRecord {
	rec := board.HandoffRecord{
		TaskID:        taskID,
		FromAgent:     fromAgent,
		TriggerMetric: metric,
		TriggerReason: reason,
		Usage:         res.Usage,
		Issue:         extractIssue(job.Prompt),
		Completed:     clip(strings.TrimSpace(res.Response)),
		Remaining:     "원래 요청의 남은 작업을 이어서 완료",
		PR:            extractPR(res.Response),
		VerifyResult:  verifySummary(job),
		NextCommand:   nextCommandFor(job),
	}
	if rec.Usage == nil {
		rec.Usage = job.Usage
	}
	rec.Evidence, rec.Unverified = extractEvidenceAndUnverified(res.Response)
	if rec.Issue == "" {
		rec.Unverified = appendUnique(rec.Unverified, "이슈 번호: 프롬프트에서 확인되지 않음")
	}
	if rec.PR == "" {
		rec.Unverified = appendUnique(rec.Unverified, "PR: 아직 생성되지 않았거나 응답에 없음")
	}
	d.populateCoordinatorSnapshot(&rec, fromAgent)
	d.populateGitState(ctx, taskID, job.Cwd, &rec)
	return rec
}

func (d *Dispatcher) populateCoordinatorSnapshot(rec *board.HandoffRecord, agentID string) {
	lease, err := d.Board.GetCoordinator()
	if err != nil || lease == nil {
		return
	}
	if lease.Leader == agentID && board.CoordinatorStatus(lease, time.Now()) == "active" {
		rec.WasCoordinator = true
		rec.ExpectedTerm = lease.Term
	}
}

func (d *Dispatcher) populateGitState(ctx context.Context, taskID, cwd string, rec *board.HandoffRecord) {
	if strings.TrimSpace(cwd) == "" {
		rec.Unverified = appendUnique(rec.Unverified, "git 상태: 작업 디렉터리 미지정")
		return
	}
	gctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	head, err := gitWorktree(gctx, cwd, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		rec.Unverified = appendUnique(rec.Unverified, "git 상태: 저장소가 아니거나 HEAD 확인 불가")
		return
	}
	rec.Commit = head
	if branch, berr := gitWorktree(gctx, cwd, "rev-parse", "--abbrev-ref", "HEAD"); berr == nil {
		rec.Branch = branch
	}
	rec.Evidence = appendUnique(rec.Evidence, fmt.Sprintf("git=%s@%s", rec.Branch, shortSHA(rec.Commit)))
	d.captureDirtyCheckpoint(gctx, taskID, cwd, rec)
}

func (d *Dispatcher) refreshGitCheckpoint(ctx context.Context, taskID, cwd string, rec *board.HandoffRecord) {
	if strings.TrimSpace(cwd) == "" {
		return
	}
	gctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	prev := rec.CheckpointCommit
	d.captureDirtyCheckpoint(gctx, taskID, cwd, rec)
	if rec.CheckpointCommit != "" && rec.CheckpointCommit != prev {
		_, _ = d.Board.UpdateJobHandoff(taskID, runnerID, rec.ID, func(_ *board.Task, h *board.HandoffRecord) error {
			h.CheckpointCommit, h.CheckpointRef, h.Evidence = rec.CheckpointCommit, rec.CheckpointRef, rec.Evidence
			return nil
		})
	}
}

func (d *Dispatcher) captureDirtyCheckpoint(ctx context.Context, taskID, cwd string, rec *board.HandoffRecord) {
	status, err := gitWorktree(ctx, cwd, "status", "--porcelain")
	if err != nil || strings.TrimSpace(status) == "" {
		return
	}
	commit, cerr := checkpointFiles(ctx, cwd, taskID)
	if cerr != nil {
		rec.Unverified = appendUnique(rec.Unverified, "체크포인트 생성 실패: "+cerr.Error())
		return
	}
	rec.CheckpointCommit = commit
	rec.CheckpointRef = checkpointRef(taskID, commit)
	rec.Evidence = appendUnique(rec.Evidence, fmt.Sprintf("checkpoint=%s (%s)", commit, rec.CheckpointRef))
}

func (d *Dispatcher) captureSenderHandoffNote(ctx context.Context, r *jobRun, job board.TaskJob, rec *board.HandoffRecord) {
	if r.backend == nil || r.t.sid == "" || readOnlyJob(job) || ctx.Err() != nil {
		d.markHandoffCaptured(r.t.taskID, rec, "")
		return
	}
	if _, oneshot := r.backend.(commandBackend); oneshot {
		d.markHandoffCaptured(r.t.taskID, rec, "")
		return
	}
	turnCtx, cancel := context.WithTimeout(ctx, handoffCaptureTimeout)
	defer cancel()
	if err := reconnectJob(turnCtx, r, job); err != nil {
		d.markHandoffCaptured(r.t.taskID, rec, "송신 세션 재연결 실패로 저장된 기록으로 인계: "+err.Error())
		return
	}
	out, err := runWatchedTurn(turnCtx, r.backend, &r.t, job, senderHandoffPrompt(*rec), nil)
	if err != nil {
		d.markHandoffCaptured(r.t.taskID, rec, "인계 중 송신 세션 종료("+err.Error()+") — 저장된 기록·체크포인트로 계속함")
		return
	}
	mergeStructuredNote(rec, out.Response)
	d.refreshGitCheckpoint(ctx, r.t.taskID, job.Cwd, rec)
	d.markHandoffCaptured(r.t.taskID, rec, "")
}

func (d *Dispatcher) markHandoffCaptured(taskID string, rec *board.HandoffRecord, unverifiedNote string) {
	rec.NoteCaptured = true
	if unverifiedNote != "" {
		rec.Unverified = appendUnique(rec.Unverified, unverifiedNote)
	}
	updated, err := d.Board.UpdateJobHandoff(taskID, runnerID, rec.ID, func(_ *board.Task, h *board.HandoffRecord) error {
		h.NoteCaptured = true
		h.Completed, h.Remaining = rec.Completed, rec.Remaining
		h.PR, h.VerifyResult, h.NextCommand = rec.PR, rec.VerifyResult, rec.NextCommand
		h.Evidence, h.Unverified = rec.Evidence, rec.Unverified
		h.CheckpointCommit, h.CheckpointRef = rec.CheckpointCommit, rec.CheckpointRef
		return nil
	})
	if err == nil {
		*rec = updated
	}
}

func (d *Dispatcher) attachHandoffNote(taskID string, job board.TaskJob, rec *board.HandoffRecord) {
	if readOnlyJob(job) || strings.TrimSpace(job.Cwd) == "" {
		return
	}
	name := ".dok3-handoff-" + taskID + ".md"
	if err := os.WriteFile(filepath.Join(job.Cwd, name), []byte(formatHandoffMarkdown(*rec)), 0o600); err != nil {
		return
	}
	rec.NoteFile = name
	_, _ = d.Board.UpdateJobHandoff(taskID, runnerID, rec.ID, func(t *board.Task, h *board.HandoffRecord) error {
		h.NoteFile = name
		for _, a := range t.Artifacts {
			if a.Name == "handoff" && a.Path == name {
				return nil
			}
		}
		t.Artifacts = append(t.Artifacts, board.Artifact{Name: "handoff", Path: name})
		return nil
	})
}
