package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/acp"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

const (
	defaultJobAttempts = 3
	maxJobAttempts     = 10
	verifyTimeout      = 10 * time.Minute
	verifyOutputLimit  = 4000
)

// runnerID 는 이 프로세스를 다른 실행(재시작 전 프로세스 포함)과 구분한다
var runnerID = fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())

// jobRun 은 한 작업을 실행하는 데 필요한 값이다
type jobRun struct {
	agentID       string
	backend       jobBackend
	t             agyTurn
	prompt        string
	sessionPolicy *jobsConfig
	// contract 는 위임 프롬프트 계약 검사 결과다(#98). warn 경고는 응답과 완료 답장에 남긴다
	contract PromptContractReport
	// verifyFirst 는 검증 단계에서 멈춘 작업을 턴 없이 검증부터 잇게 한다
	verifyFirst bool
	// strict 는 턴마다 기록된 세션에 다시 붙고, 붙지 못하면 새 세션으로 넘어가지 않는다
	strict bool
	// handOff 는 보류로 끝나 잠금 해제 뒤 실행 주체를 비워야 함을 뜻한다
	handOff bool
	// recovered 는 런타임 오류 뒤 재시도한 적이 있음을 뜻한다
	recovered bool
	// switched 는 방금 대체 에이전트로 넘겨 이전 에이전트의 턴 결과를 버려야 함을 뜻한다
	switched bool
}

// runJob 은 완료 조건을 만족할 때까지 턴과 검증을 반복한다. 보드 갱신은 모두 소유자 검사를 거친다.
func (d *Dispatcher) runJob(ctx context.Context, r jobRun) (AgyDelegateResult, error) {
	if r.sessionPolicy == nil { // recovered jobs use the current host configuration
		cfg, _ := loadJobsConfig()
		r.sessionPolicy = &cfg
	}
	r.configureSessionPool()
	out, err := d.runJobLoop(ctx, &r)
	// 프롬프트 계약 경고(#98)를 응답에 남긴다. 오류·대체 넘김 뒤 응답이라도 붙인다.
	out.BoardWarning = joinWarnings(out.BoardWarning, r.contract.Warning)
	out.Agent, out.Protocol, out.recovered = r.agentID, r.backend.protocol(), r.recovered
	return out, err
}

func (r *jobRun) configureSessionPool() {
	if b, ok := r.backend.(acpBackend); ok && r.sessionPolicy != nil {
		ttl, _ := r.sessionPolicy.idleTTL()
		b.pool.SetIdleTTL(ttl)
	}
}

// runJobLoop 은 runJob 의 본체다. 대체 에이전트로 넘기면 r 의 실행기가 바뀐다.
func (d *Dispatcher) runJobLoop(ctx context.Context, r *jobRun) (AgyDelegateResult, error) {
	stop := d.keepJobAlive(ctx, r.t.taskID, r.t.from)
	defer stop()
	defer d.releaseSuspended(r) // defer 는 역순이라 release() 다음에 실행된다
	release, err := d.guardCheckout(r.t.cwd, r.t.from, r.agentID, r.t.prompt, r.t.taskID, r.t.sid)
	if err != nil {
		return AgyDelegateResult{}, err
	}
	defer release()
	res := jobTurn{TurnResult: acp.TurnResult{SessionID: r.t.sid, ToolCalls: []string{}}}
	skipTurn := r.verifyFirst
	for {
		if r.switched {
			res, r.switched = jobTurn{TurnResult: acp.TurnResult{ToolCalls: []string{}}}, false
		}
		job, err := d.jobSnapshot(r.t.taskID)
		if err != nil {
			return AgyDelegateResult{}, err
		}
		if job.Phase == board.JobHandingOff && job.Handoff != nil {
			oc := d.runHandoff(ctx, r, job, res, *job.Handoff)
			if oc.done {
				return oc.out, oc.err
			}
			skipTurn = false
			continue
		}
		if job.Phase == board.JobSettling && job.Settlement != nil {
			oc := d.runSettlement(ctx, r, job, res)
			if oc.done {
				return oc.out, oc.err
			}
			skipTurn = false
			continue
		}
		if !skipTurn {
			if oc, stopped := d.stopBeforeTurn(ctx, r, job, res); stopped {
				return oc.out, oc.err
			}
			if prepared, prepErr := d.prepareJobTurn(ctx, r, job); prepErr != nil {
				if oc, stopped := d.stopBeforeTurn(ctx, r, job, res); stopped {
					return oc.out, oc.err
				}
				return AgyDelegateResult{}, prepErr
			} else {
				job = prepared
			}
			if r.switched { // 재연결 실패로 방금 넘겼다
				res, r.switched = jobTurn{TurnResult: acp.TurnResult{ToolCalls: []string{}}}, false
			}
			var oc turnOutcome
			res, oc = d.runJobTurn(ctx, r, job)
			if oc.done {
				return oc.out, oc.err
			}
			if !oc.verify {
				continue
			}
		}
		skipTurn = false
		if out, done, err := d.runJobVerify(ctx, r, job, res); done {
			return out, err
		}
	}
}

// prepareJobTurn 은 strict 면 기록된 세션에 먼저 다시 붙고(그동안 단계는 reconnecting), 붙은 뒤에야
// 시도 횟수를 올린다. 재연결에 실패하면 턴을 쓰지 않고 작업을 interrupted 로 둔다.
func (d *Dispatcher) prepareJobTurn(ctx context.Context, r *jobRun, job board.TaskJob) (board.TaskJob, error) {
	t := &r.t
	if r.strict {
		reason := "기록된 런타임 세션이 없어 같은 맥락으로 이어갈 수 없음"
		err := fmt.Errorf("%s: %s", t.taskID, reason)
		if t.sid != "" {
			_, _ = d.Board.UpdateOwnedJob(t.taskID, runnerID, func(task *board.Task) error {
				task.Job.Phase = board.JobReconnecting
				return nil
			})
			err = reconnectJob(ctx, r, job)
			reason = "런타임 세션 재연결 실패"
		}
		if ctx.Err() != nil {
			return board.TaskJob{}, ctx.Err()
		}
		if err != nil && !d.failOver(r, reason+": "+err.Error(), "") {
			d.interruptJob(t.taskID, reason+": "+err.Error())
			return board.TaskJob{}, err
		}
	}
	return d.beginJobAttempt(t.taskID, true)
}

// jobSnapshot 은 소유자 검사 없이 현재 작업 명세를 읽는다
func (d *Dispatcher) jobSnapshot(taskID string) (board.TaskJob, error) {
	t, err := d.Board.GetTask(taskID)
	if err != nil {
		return board.TaskJob{}, err
	}
	if t.Job == nil {
		return board.TaskJob{}, fmt.Errorf("%s: %w", taskID, board.ErrNoJob)
	}
	return *t.Job, nil
}

// runJobTurn 은 턴 하나를 실행하고 다음 행동(종료·검증·다음 턴)을 정한다(#67)
func (d *Dispatcher) runJobTurn(ctx context.Context, r *jobRun, job board.TaskJob) (jobTurn, turnOutcome) {
	t := &r.t
	prompt := r.prompt
	if job.UntilDone {
		prompt = withDoneContract(prompt)
	}
	prompt = withContractAppendix(prompt, job.Verify) // 검증·보고 형식은 자동으로 붙인다(#98)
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
	case job.Verify != "":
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

// closeJob 은 소유자를 확인하고 작업을 state 로 닫는다. 소유권을 잃었으면 경고만 남긴다.
func (d *Dispatcher) closeJob(r *jobRun, res jobTurn, state, content string, mut func(*board.TaskJob)) (AgyDelegateResult, error) {
	out := agyResult(r.agentID, r.t, res, "")
	if state == "canceled" && strings.TrimSpace(content) == "" {
		content = "(취소됨: 응답 없음)"
	}
	// 프롬프트 계약 경고(#98)는 완료 답장에도 남겨 위임자가 볼 수 있게 한다.
	if r.contract.Warning != "" {
		content = strings.TrimSpace(content + "\n\n" + r.contract.Warning)
	}
	keepSession := r.t.sessionName != ""
	update := func(job *board.TaskJob) {
		if mut != nil {
			mut(job)
		}
		keepSession = keepSession || job.Resume == board.ResumeSession
	}
	if err := d.Board.FinishOwnedJob(r.t.taskID, runnerID, r.agentID, r.t.from, content, state, res.SessionID, update); err != nil {
		out.BoardWarning = err.Error()
	} else {
		if state == "completed" || state == "failed" || state == "canceled" {
			r.releaseFinishedSession(keepSession)
		}
		d.notifyJob(r.sessionPolicy, r.t.taskID, r.agentID, state, r.t.cwd, content)
	}
	return out, nil
}

func (r *jobRun) releaseFinishedSession(keepSession bool) {
	b, ok := r.backend.(acpBackend)
	if !ok || r.t.sid == "" || r.sessionPolicy == nil {
		return
	}
	if closeOnDone := r.sessionPolicy.CloseSessionOnDone; closeOnDone != nil && !*closeOnDone {
		return
	}
	b.pool.ReleaseSession(r.t.sid, keepSession)
}

func agyResult(agentID string, t agyTurn, res jobTurn, warning string) AgyDelegateResult {
	return AgyDelegateResult{
		extra: res, Agent: agentID, Protocol: agyProtocol, SessionID: res.SessionID, SessionName: t.sessionName,
		TaskID: t.taskID, BoardWarning: warning, Response: res.Response, ToolCalls: res.ToolCalls,
		StopReason: res.StopReason, ReusedProcess: res.ReusedProcess,
	}
}

// beginJobAttempt 는 소유자 검사 후 단계를 running 으로 두고, 턴을 돌릴 때만 시도 횟수를 올린다
func (d *Dispatcher) beginJobAttempt(taskID string, countTurn bool) (board.TaskJob, error) {
	t, err := d.Board.UpdateOwnedJob(taskID, runnerID, func(t *board.Task) error {
		if countTurn {
			t.Job.Attempts++
		}
		t.Job.Phase, t.Job.NotBefore, t.Job.FreshResume = board.JobRunning, 0, false
		t.State = "working"
		return nil
	})
	if err != nil {
		return board.TaskJob{}, err
	}
	return *t.Job, nil
}
