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
	"github.com/LeeYudok/dok3orchestrator/internal/turnwatch"
)

const (
	maxSettlementAttempts = 2
	settlementTurnLimit   = 90 * time.Second
)

// exhaustJob schedules a separate note-writing phase before handing off or stopping.
func (d *Dispatcher) exhaustJob(r *jobRun, job board.TaskJob, res jobTurn, state, reason string) turnOutcome {
	if r.t.sid == "" || readOnlyJob(job) {
		return d.finishExhausted(r, res, state, reason)
	}
	if _, oneshot := r.backend.(commandBackend); oneshot {
		return d.finishExhausted(r, res, state, reason)
	}
	_, err := d.Board.UpdateOwnedJob(r.t.taskID, runnerID, func(t *board.Task) error {
		t.Job.Phase, t.Job.LastError = board.JobSettling, reason
		t.Job.Settlement = &board.JobSettlement{State: state, Reason: reason, Reply: clip(res.Response)}
		return nil
	})
	if err != nil {
		return turnOutcome{done: true, out: agyResult(r.agentID, r.t, res, err.Error()), err: err}
	}
	return turnOutcome{}
}

func (d *Dispatcher) runSettlement(ctx context.Context, r *jobRun, job board.TaskJob, res jobTurn) turnOutcome {
	s := job.Settlement
	if res.SessionID == "" {
		res.SessionID = r.t.sid
	}
	if res.Response == "" {
		res.Response = s.Reply
	}
	name := ".dok3-settlement-" + r.t.taskID + "-" + r.agentID + ".md"
	if noteExists(r.t.cwd, name) {
		s.Note = name
	}
	if ctx.Err() != nil {
		return d.stopSettlement(ctx, r, job, res)
	}
	switch {
	case s.Note != "":
		return d.finishSettlement(r, res, s, "진행 기록: "+s.Note)
	case s.Attempts >= maxSettlementAttempts || r.t.sid == "":
		return d.finishSettlement(r, res, s, "진행 기록을 남기지 못함")
	}
	return d.writeSettlement(ctx, r, job, res, name)
}

func (d *Dispatcher) writeSettlement(ctx context.Context, r *jobRun, job board.TaskJob, res jobTurn, name string) turnOutcome {
	turnCtx, cancel := context.WithTimeout(ctx, settlementTurnLimit)
	defer cancel()
	if err := reconnectJob(turnCtx, r, job); err != nil {
		if ctx.Err() != nil {
			return d.stopSettlement(ctx, r, job, res)
		}
		return d.finishSettlement(r, res, job.Settlement, "마무리 세션 재연결 실패: "+err.Error())
	}
	_, err := d.Board.UpdateOwnedJob(r.t.taskID, runnerID, func(t *board.Task) error {
		t.Job.Settlement.Attempts++
		return nil
	})
	if err != nil {
		return turnOutcome{done: true, out: agyResult(r.agentID, r.t, res, err.Error()), err: err}
	}
	out, turnErr := runWatchedTurn(turnCtx, r.backend, &r.t, job, settlementPrompt(name, job.Settlement.Reason), nil)
	if noteExists(r.t.cwd, name) {
		job.Settlement.Note = name
	}
	if out.ExplicitCancel {
		return d.stopSettlement(context.WithoutCancel(ctx), r, job, res)
	}
	if ctx.Err() != nil || (turnCtx.Err() == nil && turnErr == nil && out.StopReason == "cancelled") {
		return d.stopSettlement(ctx, r, job, res)
	}
	if job.Settlement.Note != "" {
		return d.finishSettlement(r, res, job.Settlement, "진행 기록: "+job.Settlement.Note)
	}
	if turnCtx.Err() != nil || errors.Is(turnErr, turnwatch.ErrStalled) {
		return d.finishSettlement(r, res, job.Settlement, "마무리 턴 상한에 걸려 진행 기록을 남기지 못함")
	}
	if isQuotaError(turnErr) {
		return d.finishSettlement(r, res, job.Settlement, "사용량 한도로 진행 기록을 남기지 못함")
	}
	return turnOutcome{} // 다음 반복에서 파일과 마무리 시도 횟수를 함께 확인한다
}

func noteExists(cwd, name string) bool {
	info, err := os.Lstat(filepath.Join(cwd, name))
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

func settlementPrompt(name, reason string) string {
	return fmt.Sprintf("작업 시도를 다 썼다. 새 작업을 시작하지 마라. 현재 작업 폴더의 `%s`에 진행 기록을 남겨라. "+
		"끝낸 일, 실제로 확인한 결과, 남은 일, 다음 담당자가 먼저 확인할 내용을 기록하라. "+
		"응답에만 쓰지 말고 파일을 저장하라. 작업 중단 사유: %s", name, reason)
}

func (d *Dispatcher) stopSettlement(ctx context.Context, r *jobRun, job board.TaskJob, res jobTurn) turnOutcome {
	if deadlineHit(ctx) {
		reason := "마무리 턴 중 실행 시간 상한에 걸림"
		out := agyResult(r.agentID, r.t, res, "")
		out.StopReason = "interrupted"
		if job.Resume == board.ResumeSession {
			r.handOff, out.StopReason = true, "suspended"
		}
		task, err := d.Board.UpdateOwnedJob(r.t.taskID, runnerID, func(t *board.Task) error {
			t.Job.LastError, t.Job.Settlement.Note = reason, job.Settlement.Note
			if !r.handOff {
				t.State, t.Job.Phase = "input-required", board.JobInterrupted
			}
			return nil
		})
		if err != nil {
			out.BoardWarning = err.Error()
		} else {
			st := "input-required"
			if r.handOff {
				st = "suspended"
			}
			d.notifyTask(r.sessionPolicy, task, st, reason)
		}
		return turnOutcome{done: true, out: out}
	}
	out, _ := d.closeJob(r, res, "canceled", "마무리 턴 중 취소됨", func(j *board.TaskJob) {
		j.Settlement.Note = job.Settlement.Note
	})
	out.StopReason = "cancelled"
	return turnOutcome{done: true, out: out, err: ctx.Err()}
}

func (d *Dispatcher) finishSettlement(r *jobRun, res jobTurn, s *board.JobSettlement, note string) turnOutcome {
	_, err := d.Board.UpdateOwnedJob(r.t.taskID, runnerID, func(t *board.Task) error {
		t.Job.Settlement.Note = s.Note
		return nil
	})
	if err != nil {
		return turnOutcome{done: true, out: agyResult(r.agentID, r.t, res, err.Error()), err: err}
	}
	return d.finishExhausted(r, res, s.State, s.Reason+"\n"+note)
}

func (d *Dispatcher) finishExhausted(r *jobRun, res jobTurn, state, reason string) turnOutcome {
	if res.SessionID == "" {
		res.SessionID = r.t.sid
	}
	if d.failOver(r, reason, res.Response) {
		return turnOutcome{}
	}
	if job, err := d.jobSnapshot(r.t.taskID); err == nil && job.Resume == board.ResumeSession && job.QuotaWaits < maxQuotaWaits {
		if until := d.earliestCandidateCooldown("", job.Fallback); until > 0 {
			return d.suspendUntilCooldown(r, res, until, reason)
		}
	}
	content := strings.TrimSpace(res.Response + "\n\n" + reason)
	out, err := d.closeJob(r, res, state, content, func(j *board.TaskJob) {
		j.LastError = reason
		if state == "input-required" {
			j.Phase = board.JobInterrupted
		}
	})
	if err == nil && state == "failed" {
		err = fmt.Errorf("%s", reason)
	}
	return turnOutcome{done: true, out: out, err: err}
}

func (d *Dispatcher) suspendUntilCooldown(r *jobRun, res jobTurn, until float64, reason string) turnOutcome {
	task, uerr := d.Board.UpdateOwnedJob(r.t.taskID, runnerID, func(t *board.Task) error {
		t.Job.Phase, t.Job.NotBefore, t.Job.FreshResume = board.JobSuspended, until, true
		t.Job.QuotaWaits++
		t.Job.LastError = "보류: " + reason + " — 대체 에이전트 쿨다운 해제(" + time.Unix(int64(until), 0).Format("2006-01-02 15:04:05") + ") 이후 다시 시도"
		return nil
	})
	out := agyResult(r.agentID, r.t, res, "")
	out.StopReason = "suspended"
	if uerr != nil {
		out.BoardWarning = uerr.Error()
	} else {
		d.notifyTask(r.sessionPolicy, task, "suspended", task.Job.LastError)
	}
	r.handOff = true
	return turnOutcome{done: true, out: out}
}
