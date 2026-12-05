package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/acp"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// doneMarker 는 에이전트가 작업을 모두 끝냈을 때 응답 마지막 줄에 쓰는 완료 표시다(#67)
const doneMarker = "DOK3_DONE"

// retryBackoff 는 런타임 오류 뒤 다음 시도까지 기다리는 시간이다. 테스트에서 줄인다.
var retryBackoff = func(attempt int) time.Duration { return time.Duration(attempt) * 5 * time.Second }

// turnOutcome 은 턴 하나를 마친 뒤의 다음 행동이다. done 이 아니고 verify 도 아니면 다음 턴을 보낸다.
type turnOutcome struct {
	done   bool
	verify bool
	out    AgyDelegateResult
	err    error
}

func withDoneContract(prompt string) string {
	return prompt + "\n\n---\n작업 규칙: 요청을 끝까지 완료하라. 확인 질문으로 멈추지 말고 합리적인 가정으로 진행한 뒤 가정을 결과에 적어라. " +
		"모든 작업과 확인이 끝났을 때만 응답의 마지막 줄에 `" + doneMarker + "` 한 줄을 쓴다. 남은 일이 있으면 그 줄을 쓰지 않는다."
}

// withContractAppendix 는 위임자가 빠뜨려도 작업자가 자율 실행 원칙·검증 명령·보고 형식을 받게 한다(#98·#114).
// 완료 계약(doneMarker)처럼 작업자 프롬프트 뒤에 덧붙인다. verify 명령이 있으면 명령을 알려 주고,
// 없으면 EVIDENCE 로 직접 확인한 근거를 남기게 한다.
func withContractAppendix(prompt, verify string) string {
	b := &strings.Builder{}
	b.WriteString(prompt)
	b.WriteString("\n\n---\n자율 실행 원칙(#114):\n" + autonomousExecutionBody)
	b.WriteString("\n\n---\n보고 계약: 응답에서 확인한 결과는 `EVIDENCE: <명령 출력·파일 경로와 내용·로그 줄>` 로 남기고, " +
		"직접 확인하지 못한 것은 `UNVERIFIED: <항목 — 확인 못 한 이유>` 로 구분해 적는다(#95)." +
		"\n작업 보고에는 무엇을 했는지와 함께 브랜치·커밋 SHA·PR URL 을 적는다." +
		"\n원래 작업에 리뷰 지적·UNVERIFIED 가 남아 있으면 먼저 끝내고, 남은 일이 없으면 `request_work`(CLI `ask-work`)로 다음 일을 요청한다(#112).")
	if verify != "" {
		b.WriteString("\n완료 조건 검증 명령이 따로 주어졌다: `" + verify + "`. 응답 마지막에 직접 실행해 이 명령이 통과했는지 적어라.")
	}
	return b.String()
}

// hasDoneMarker 는 응답의 마지막 비어 있지 않은 줄이 완료 표시인지 본다. 코드 표시·굵게 표시는 무시한다.
func hasDoneMarker(resp string) bool {
	lines := strings.Split(strings.TrimSpace(resp), "\n")
	return strings.Trim(strings.TrimSpace(lines[len(lines)-1]), "`*_ ") == doneMarker
}

func stripDoneMarker(resp string) string {
	if !hasDoneMarker(resp) {
		return resp
	}
	trimmed := strings.TrimSpace(resp)
	if i := strings.LastIndex(trimmed, "\n"); i >= 0 {
		return strings.TrimSpace(trimmed[:i])
	}
	return ""
}

// stripDoneMarkers 는 각 메시지에서 완료 표시 줄을 지우고 표시만 있던 메시지는 뺀다(#73)
func stripDoneMarkers(msgs []string) []string {
	if len(msgs) == 0 {
		return msgs
	}
	out := make([]string, 0, len(msgs))
	for _, msg := range msgs {
		if cleaned := stripDoneMarker(msg); cleaned != "" {
			out = append(out, cleaned)
		}
	}
	return out
}

func continuePrompt(original string) string {
	return "아직 완료 표시(" + doneMarker + ")가 없다. 이 세션에서 지금까지 한 일과 작업 폴더 상태를 확인하고, 남은 작업을 계속해서 끝내라. " +
		"이미 끝낸 단계는 반복하지 마라.\n\n원래 요청:\n\n" + original
}

func errorResumePrompt(original string, err error) string {
	return fmt.Sprintf("직전 턴이 런타임 오류로 끊겼다(%v). 이 세션의 진행 내용과 작업 폴더 상태를 확인하고 남은 작업을 이어서 끝내라. "+
		"이미 끝낸 단계는 반복하지 마라.\n\n원래 요청:\n\n%s", err, original)
}

func deadlineHit(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.DeadlineExceeded)
}

// continueUntilDone 은 완료 표시 없이 끝난 턴 뒤에 같은 세션으로 계속하게 한다. 시도를 다 쓰면 사람 확인으로 넘긴다.
func (d *Dispatcher) continueUntilDone(r *jobRun, job board.TaskJob, res jobTurn) turnOutcome {
	reason := fmt.Sprintf("완료 표시(%s) 없이 시도 %d/%d 회를 모두 씀", doneMarker, job.Attempts, job.MaxAttempts)
	return d.continueOrStop(r, job, res, continuePrompt(r.t.prompt), reason)
}

// continueOrStop 은 시도가 남았으면 next 프롬프트로 같은 세션에서 잇고, 다 썼으면 대체 에이전트로 넘기거나
// 사람 확인(input-required)으로 넘긴다. reason 은 시도를 다 썼을 때의 사유다.
func (d *Dispatcher) continueOrStop(r *jobRun, job board.TaskJob, res jobTurn, next, reason string) turnOutcome {
	if job.Attempts < job.MaxAttempts {
		r.prompt = next
		r.strict = r.strict || r.t.sid != ""
		return turnOutcome{}
	}
	return d.exhaustJob(r, job, res, "input-required", reason)
}

// turnError 는 런타임 오류를 처리한다. 시간 상한이면 보류, 명시 취소면 canceled,
// 시도가 남았으면 백오프 후 같은 세션에 다시 붙어 이어 가고, 다 썼으면 failed 로 닫는다.
func (d *Dispatcher) turnError(ctx context.Context, r *jobRun, job board.TaskJob, err error) turnOutcome {
	res := jobTurn{TurnResult: acp.TurnResult{SessionID: r.t.sid, ToolCalls: []string{}}}
	switch {
	case deadlineHit(ctx):
		return d.suspendJob(r, job, res, "실행 시간 상한에 걸림: "+err.Error(), board.JobSuspended)
	case ctx.Err() != nil:
		out, _ := d.closeJob(r, res, "canceled", "실행 오류: "+err.Error(), func(j *board.TaskJob) { j.LastError = err.Error() })
		return turnOutcome{done: true, out: out, err: err}
	case isQuotaError(err):
		return d.handleQuota(r, job, res, err)
	case job.Attempts < job.MaxAttempts:
		_, _ = d.Board.UpdateOwnedJob(r.t.taskID, runnerID, func(t *board.Task) error {
			t.Job.LastError = "재시도 예정: " + err.Error()
			return nil
		})
		select {
		case <-time.After(retryBackoff(job.Attempts)):
		case <-ctx.Done():
			return d.turnError(ctx, r, job, err)
		}
		r.prompt = errorResumePrompt(r.t.prompt, err)
		r.recovered = true
		r.strict = r.t.sid != ""
		return turnOutcome{}
	}
	reason := fmt.Sprintf("실행 오류로 시도 %d/%d 회를 모두 씀: %v", job.Attempts, job.MaxAttempts, err)
	oc := d.exhaustJob(r, job, res, "failed", reason)
	if oc.err != nil {
		oc.err = err
	}
	return oc
}

// stopBeforeTurn 은 새 턴을 시작하기 전에 컨텍스트를 확인한다. 시간 상한이면 시도를 쓰지 않고 보류하고,
// 명시 취소면 canceled 로 닫는다(#67).
func (d *Dispatcher) stopBeforeTurn(ctx context.Context, r *jobRun, job board.TaskJob, res jobTurn) (turnOutcome, bool) {
	switch {
	case deadlineHit(ctx):
		return d.suspendJob(r, job, res, "실행 시간 상한에 걸려 다음 턴을 보내지 않음", board.JobSuspended), true
	case ctx.Err() != nil:
		out, _ := d.closeJob(r, res, "canceled", "다음 턴 전에 취소됨", nil)
		return turnOutcome{done: true, out: out, err: ctx.Err()}, true
	}
	return turnOutcome{}, false
}

// suspendJob 은 실행 시간 상한에 걸린 작업을 닫지 않는다(#67). 이어 갈 수 있으면 state 는 working 으로 두고
// 실행 주체를 비워, 상주 서버의 복구 감시(같은 프로세스 포함)가 같은 세션에서 잇게 한다. phase 가
// verifying 이면 그대로 두어 복구가 검증부터 다시 하게 한다. 재개 정책이 manual 이거나 시도를 다 썼으면
// 바로 사람 확인(input-required)으로 넘긴다.
func (d *Dispatcher) suspendJob(r *jobRun, job board.TaskJob, res jobTurn, reason, phase string) turnOutcome {
	out := agyResult(r.agentID, r.t, res, "")
	out.StopReason = "suspended"
	if fresh, err := d.jobSnapshot(r.t.taskID); err == nil {
		job.VerifyRuns = fresh.VerifyRuns // 방금 시작한 검증까지 센다
	}
	resumable := job.Resume == board.ResumeSession &&
		((phase == board.JobVerifying && job.VerifyRuns < job.MaxAttempts) ||
			(phase != board.JobVerifying && job.Attempts < job.MaxAttempts) || // 세션이 아직 없으면 새 세션으로 다시 시작한다(#99)
			len(job.Fallback) > 0) // 스스로 잇지 못해도 복구가 대체 에이전트로 넘긴다
	if !resumable {
		d.interruptJob(r.t.taskID, reason+". 자동으로 이어 갈 수 없음(재개 정책·시도 횟수·세션 확인)")
		out.StopReason = "interrupted"
		return turnOutcome{done: true, out: out}
	}
	fresh := r.t.sid == "" // 기록된 세션이 없으면 재개가 새 세션으로 처음부터 다시 한다(#82·#99)
	task, err := d.Board.UpdateOwnedJob(r.t.taskID, runnerID, func(t *board.Task) error {
		t.Job.Phase, t.Job.LastError, t.Job.FreshResume = phase, "보류: "+reason, fresh
		return nil
	})
	if err != nil {
		out.BoardWarning = err.Error()
	} else {
		d.notifyTask(r.sessionPolicy, task, "suspended", task.Job.LastError)
	}
	r.handOff = true // 작업 폴더 잠금을 푼 뒤 실행 주체를 비운다(releaseSuspended)
	return turnOutcome{done: true, out: out}
}

// releaseSuspended 는 보류한 작업의 실행 주체를 비워 복구 감시가 넘겨받게 한다. runJob 이
// 작업 폴더 잠금을 푼 다음에 불러, 넘겨받은 쪽의 guardCheckout 이 잠금 충돌로 실패하지 않게 한다.
func (d *Dispatcher) releaseSuspended(r *jobRun) {
	if !r.handOff {
		return
	}
	_, _ = d.Board.UpdateOwnedJob(r.t.taskID, runnerID, func(t *board.Task) error {
		t.Job.Runner, t.Job.RunnerPID = "", 0
		return nil
	})
}

// WatchJobs 는 ctx 가 끝날 때까지 interval 마다 고아 작업을 넘겨받는다. 상주 서버가 쓴다(#67).
func (d *Dispatcher) WatchJobs(ctx context.Context, interval time.Duration, report func(RecoverReport, error)) {
	if interval <= 0 {
		interval = time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		_, _ = d.CheckCoordinatorAbsence(time.Now())
		rep, err := d.RecoverJobs()
		srep, serr := d.ScheduleTasks()
		for _, item := range srep.Dispatched {
			rep.Scheduled = append(rep.Scheduled, item.TaskID)
		}
		if err == nil && serr != nil {
			err = serr
		}
		if report != nil {
			report(rep, err)
		}
		_, _ = d.SweepAssignments(time.Now())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// StartWatch 는 WatchJobs 를 백그라운드로 띄운다. Close 가 먼저 멈추고 끝날 때까지 기다린다.
func (d *Dispatcher) StartWatch(interval time.Duration, report func(RecoverReport, error)) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	d.watchMu.Lock()
	d.watchStop = func() {
		cancel()
		<-done
	}
	d.watchMu.Unlock()
	go func() {
		defer close(done)
		d.WatchJobs(ctx, interval, report)
	}()
}

func (d *Dispatcher) stopWatch() {
	d.watchMu.Lock()
	stop := d.watchStop
	d.watchStop = nil
	d.watchMu.Unlock()
	if stop != nil {
		stop()
	}
}
