package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// runJobTurn 은 턴 하나를 실행하고 다음 행동(종료·검증·다음 턴)을 정한다(#67)
func (d *Dispatcher) runJobTurn(ctx context.Context, r *jobRun, job board.TaskJob) (jobTurn, turnOutcome) {
	t := &r.t
	prompt := r.prompt
	// 리뷰(읽기 전용) 작업은 임시 폴더를 열고, 오케스트레이터가 직접 돌린 검증 출력을 근거로 붙인다(#96).
	if job.ReadOnly {
		r.reviewMode = true
		d.prepareReviewTurn(ctx, r, job)
	}
	if job.UntilDone {
		prompt = withDoneContract(prompt)
	}
	prompt = withContractAppendix(prompt, job.Verify) // 검증·보고 형식은 자동으로 붙인다(#98)
	if job.ReadOnly {
		prompt = withReviewAppendix(prompt, r.reviewEvidence)
	}
	res, err := runWatchedTurn(ctx, r.backend, t, job, prompt, func(sid string) {
		// 턴 시작 전에 세션 ID 를 기록해, 실행 중에도 작업 ID 로 ACP 세션을 찾을 수 있게 한다(#58).
		// 첫 턴이 오류로 끊겨도 재시도가 같은 세션에 다시 붙도록 여기서 바로 기억한다(#67).
		if t.sid == sid {
			return
		}
		t.sid = sid
		_, _ = d.Board.UpdateOwnedJob(t.taskID, runnerID, func(task *board.Task) error {
			task.SessionRef = sid
			return nil
		})
	})
	t.newSession = false
	if err != nil {
		return res, d.turnError(ctx, r, job, err)
	}
	t.sid = res.SessionID
	if ctx.Err() == nil && res.StopReason != "cancelled" {
		d.recordTurnUsage(t.taskID, res.Usage)
	}
	if t.sessionName != "" && res.SessionID != "" {
		model := res.Model
		if model == "" {
			model = t.model
		}
		_, _ = d.Board.UpsertSession(t.sessionName, r.agentID, res.SessionID, t.cwd, t.mode, model)
	}
	// 리뷰 근거를 만들지 못했고 답에도 근거가 없으면, 시도를 더 쓰지 않고 사람 확인으로 넘긴다(#96 할 일 3).
	if job.ReadOnly && r.reviewErr != "" && board.EvidenceLevel(res.Response) != board.EvidencePresent {
		why := "리뷰 근거 수집 실패: " + r.reviewErr + " (근거 없이 리뷰를 끝내지 않음, 시도 " +
			fmt.Sprintf("%d/%d", job.Attempts, job.MaxAttempts) + "회)"
		out, err := d.closeJob(r, res, "input-required", strings.TrimSpace(res.Response+"\n\n"+why), func(j *board.TaskJob) {
			j.Phase, j.LastError = board.JobInterrupted, why
		})
		return res, turnOutcome{done: true, out: out, err: err}
	}
	done := hasDoneMarker(res.Response)
	if job.UntilDone {
		res.Response = stripDoneMarker(res.Response)
		res.AllMessages = stripDoneMarkers(res.AllMessages)
	}
	switch {
	case res.StopReason == "cancelled" && !res.ExplicitCancel && deadlineHit(ctx):
		return res, d.suspendJob(r, job, res, "실행 시간 상한에 걸려 턴을 멈춤", board.JobSuspended)
	case res.StopReason == "cancelled":
		out, err := d.closeJob(r, res, "canceled", res.Response, nil) // 취소는 성공 완료와 구분한다(#59)
		return res, turnOutcome{done: true, out: out, err: err}
	case job.UntilDone && !done:
		if metric, reason, ok := evaluatePreemptiveThreshold(res.Usage, r.sessionPolicy); ok {
			return res, d.preemptiveHandoff(ctx, r, job, res, metric, reason)
		}
		return res, d.continueUntilDone(r, job, res) // 완료 표시가 없으면 verify 를 돌리지 않고 이어 간다
	case job.Verify != "" && !job.ReadOnly:
		return res, turnOutcome{verify: true}
	case !job.UntilDone && strings.TrimSpace(res.Response) == "":
		out, err := d.closeJob(r, res, "input-required", "(빈 응답: 완료 여부를 확인해야 함)", func(j *board.TaskJob) {
			j.Phase, j.LastError = board.JobInterrupted, "빈 응답"
		})
		return res, turnOutcome{done: true, out: out, err: err}
	}
	return res, d.judgeOrComplete(ctx, r, job, res)
}

// runJobVerify 는 완료 조건을 검사한다. 실패하고 시도가 남았으면 다음 턴 프롬프트를 준비한다.
func (d *Dispatcher) runJobVerify(ctx context.Context, r *jobRun, job board.TaskJob, res jobTurn) (AgyDelegateResult, bool, error) {
	out, verr := d.verifyJob(ctx, r.t.taskID, r.t.cwd, job.Verify)
	switch {
	case errors.Is(verr, board.ErrJobClosed) || errors.Is(verr, board.ErrNotJobOwner):
		return agyResult(r.agentID, r.t, res, verr.Error()), true, nil
	case deadlineHit(ctx):
		oc := d.suspendJob(r, job, res, "완료 조건 검증 중 실행 시간 상한에 걸림", board.JobVerifying)
		return oc.out, true, oc.err
	case ctx.Err() != nil:
		res2, err := d.closeJob(r, res, "canceled", "완료 조건 검증 중 취소됨", nil)
		return res2, true, err
	case verr == nil:
		res.Response = verifiedReply(res.Response, job.Verify)
		res2, err := d.closeJob(r, res, "completed", res.Response, func(j *board.TaskJob) {
			j.Verified, j.LastError = true, ""
		})
		return res2, true, err
	case job.Attempts >= job.MaxAttempts:
		reason := fmt.Sprintf("완료 조건 검증 실패(%d/%d회): %s\n%s", job.Attempts, job.MaxAttempts, job.Verify, out)
		oc := d.exhaustJob(r, job, res, "failed", reason)
		return oc.out, oc.done, oc.err
	}
	if metric, reason, ok := evaluatePreemptiveThreshold(res.Usage, r.sessionPolicy); ok {
		job.LastError = fmt.Sprintf("검증 실패(%s): %s", job.Verify, clip(out))
		oc := d.preemptiveHandoff(ctx, r, job, res, metric, reason)
		return oc.out, oc.done, oc.err
	}
	r.prompt = verifyRetryPrompt(r.t.prompt, job.Verify, out)
	r.strict = r.strict || r.t.sid != ""
	return AgyDelegateResult{}, false, nil
}
