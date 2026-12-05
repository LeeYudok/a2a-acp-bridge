package dispatch

import (
	"context"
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
	verifyWaitDelay    = 2 * time.Second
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
	contract     PromptContractReport
	extraWarning string // 병렬 분해·리뷰 quorum 미달 경고(#97)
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
	// reviewProbed 는 리뷰 근거(검증 명령 실행)를 한 번 만들었는지다(#96). 첫 턴에만 만든다.
	reviewProbed bool
	// reviewEvidence 는 오케스트레이터가 직접 실행한 검증 출력이다. 리뷰 프롬프트에 근거로 붙인다(#96).
	reviewEvidence string
	// reviewErr 는 리뷰 근거를 만들지 못한 이유다. 근거 없이 끝나는 리뷰를 input-required 로 멈춘다(#96).
	reviewErr string
	// reviewMode 는 읽기 전용 리뷰 작업을 뜻한다(#96). 완료 답장에 근거 상태를 덧붙이는 데 쓴다.
	reviewMode bool
}

// runJob 은 완료 조건을 만족할 때까지 턴과 검증을 반복한다. 보드 갱신은 모두 소유자 검사를 거친다.
func (d *Dispatcher) runJob(ctx context.Context, r jobRun) (AgyDelegateResult, error) {
	runCtx, cancel := context.WithCancel(ctx)
	d.registerActiveJob(r.t.taskID, cancel)
	defer func() {
		d.unregisterActiveJob(r.t.taskID)
		cancel()
	}()
	if r.sessionPolicy == nil { // recovered jobs use the current host configuration
		cfg, _ := loadJobsConfig()
		r.sessionPolicy = &cfg
	}
	r.configureSessionPool()
	out, err := d.runJobLoop(runCtx, &r)
	// 작업 완료·실패·보류·확인필요로 슬롯이 비었으므로 대기 작업을 즉시 재평가한다(#108).
	d.triggerSchedule()
	// 프롬프트 계약·병렬 분해 경고(#97·#98)를 응답에 남긴다. 오류·대체 넘김 뒤 응답이라도 붙인다.
	out.BoardWarning = joinWarnings(out.BoardWarning, joinWarnings(r.contract.Warning, r.extraWarning))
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

// closeJob 은 소유자를 확인하고 작업을 state 로 닫는다. 소유권을 잃었으면 경고만 남긴다.
func (d *Dispatcher) closeJob(r *jobRun, res jobTurn, state, content string, mut func(*board.TaskJob)) (AgyDelegateResult, error) {
	out := agyResult(r.agentID, r.t, res, "")
	// 리뷰 작업에서 근거를 못 만들었으면 완료 답장에 그 사실을 남긴다(#96 할 일 3).
	if state == "completed" && r.reviewMode {
		if note := reviewEvidenceSummary(r); note != "" {
			content = strings.TrimSpace(note + "\n\n" + content)
		}
	}
	if state == "canceled" && strings.TrimSpace(content) == "" {
		content = "(취소됨: 응답 없음)"
	}
	// 프롬프트 계약·병렬 분해 경고(#97·#98)는 완료 답장에도 남겨 위임자가 볼 수 있게 한다.
	if w := joinWarnings(r.contract.Warning, r.extraWarning); w != "" {
		content = strings.TrimSpace(content + "\n\n" + w)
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
		d.notifyCoordinatorOnFinish(r.t.taskID, r.agentID, r.t.from, state, content)
		d.notifyJob(r.sessionPolicy, r.t.taskID, r.agentID, state, r.t.cwd, content)
		if state == "completed" {
			d.autoRequestWorkOnComplete(r.sessionPolicy, r.agentID, r.t.sessionName, r.t.cwd)
		}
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
