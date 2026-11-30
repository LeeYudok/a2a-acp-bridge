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
	agentID string
	pool    *acp.SessionPool
	t       agyTurn
	prompt  string
	// verifyFirst 는 검증 단계에서 멈춘 작업을 턴 없이 검증부터 잇게 한다
	verifyFirst bool
	// strict 는 턴마다 기록된 세션에 다시 붙고, 붙지 못하면 새 세션으로 넘어가지 않는다
	strict bool
	// handOff 는 보류로 끝나 잠금 해제 뒤 실행 주체를 비워야 함을 뜻한다
	handOff bool
}

// delegateACP 는 ACP 에이전트 위임을 시작한다. 실행 명세를 보드에 저장해 재시작 후에도 이어갈 수 있게 한다(#60).
func (d *Dispatcher) delegateACP(ctx context.Context, agentID string, pool *acp.SessionPool, args map[string]any) (AgyDelegateResult, error) {
	sid, cwd := d.resolveAgentSession(agentID, args, "session_id")
	t := agyTurn{
		from: d.caller(args), cwd: cwd, sid: sid, prompt: strArg(args, "prompt", ""),
		sessionName: strArg(args, "session_name", ""), mode: strArg(args, "mode", ""), model: strArg(args, "model", ""),
	}
	spec, err := jobSpec(agentID, args)
	if err != nil {
		return AgyDelegateResult{}, err
	}
	if spec.HoldLease {
		if actor := d.PrivilegedActor(ctx); actor == "" || actor == "user" || actor != t.from {
			return AgyDelegateResult{}, fmt.Errorf("hold_lease 는 호스트가 지정한 A2A_AGENT_ID 와 같은 발신자만 쓸 수 있습니다")
		}
	}
	msg, err := d.startDelegation(ctx, args, &t.cwd, t.from, agentID, t.prompt, t.sid)
	if err != nil {
		return AgyDelegateResult{}, err
	}
	t.taskID = msg.TaskID
	spec.Prompt, spec.Cwd, spec.Mode, spec.Model, spec.SessionName = t.prompt, t.cwd, t.mode, t.model, t.sessionName
	if _, err := d.Board.UpdateTaskJob(t.taskID, &spec, nil); err != nil {
		_, _ = d.Board.UpsertTask(t.from, agentID, t.prompt, "failed", t.taskID, t.sid)
		return AgyDelegateResult{}, err
	}
	r := jobRun{agentID: agentID, pool: pool, t: t, prompt: t.prompt}
	if !boolArg(args, "async", false) {
		return d.runACPJob(ctx, r)
	}
	d.goAsync(func(actx context.Context) { _, _ = d.runACPJob(actx, r) })
	return AgyDelegateResult{
		Agent: agentID, Protocol: agyProtocol, SessionID: t.sid, SessionName: t.sessionName,
		TaskID: t.taskID, StopReason: "queued", ToolCalls: []string{}, Async: true,
	}, nil
}

func jobSpec(agentID string, args map[string]any) (board.TaskJob, error) {
	resume := strArg(args, "resume", board.ResumeSession)
	if resume != board.ResumeManual && resume != board.ResumeSession {
		return board.TaskJob{}, fmt.Errorf("resume 은 %s 또는 %s 이어야 합니다: %q", board.ResumeManual, board.ResumeSession, resume)
	}
	attempts := defaultJobAttempts
	if v, ok := args["max_attempts"]; ok && v != nil {
		n, err := poolInt(v, "max_attempts")
		if err != nil {
			return board.TaskJob{}, err
		}
		attempts = n
	}
	if attempts < 1 || attempts > maxJobAttempts {
		return board.TaskJob{}, fmt.Errorf("max_attempts 는 1~%d 이어야 합니다: %d", maxJobAttempts, attempts)
	}
	return board.TaskJob{
		Agent: agentID, Verify: strArg(args, "verify", ""), Resume: resume, HoldLease: boolArg(args, "hold_lease", false),
		UntilDone: boolArg(args, "until_done", true),
		Phase:     board.JobRunning, MaxAttempts: attempts, Runner: runnerID, RunnerPID: os.Getpid(),
	}, nil
}

// goAsync 는 요청과 분리된 컨텍스트로 백그라운드 작업을 띄우고 Close 가 기다리게 한다
func (d *Dispatcher) goAsync(fn func(context.Context)) {
	d.asyncWG.Add(1)
	go func() {
		defer d.asyncWG.Done()
		ctx, cancel := d.asyncContext()
		defer cancel()
		fn(ctx)
	}()
}

// runACPJob 은 완료 조건을 만족할 때까지 턴과 검증을 반복한다. 보드 갱신은 모두 소유자 검사를 거친다.
func (d *Dispatcher) runACPJob(ctx context.Context, r jobRun) (AgyDelegateResult, error) {
	stop := d.keepJobAlive(ctx, r.t.taskID, r.t.from)
	defer stop()
	defer d.releaseSuspended(&r) // defer 는 역순이라 release() 다음에 실행된다
	release, err := d.guardCheckout(r.t.cwd, r.t.from, r.agentID, r.t.prompt, r.t.taskID, r.t.sid)
	if err != nil {
		return AgyDelegateResult{}, err
	}
	defer release()
	res := acp.TurnResult{SessionID: r.t.sid, ToolCalls: []string{}}
	skipTurn := r.verifyFirst
	for {
		job, err := d.jobSnapshot(r.t.taskID)
		if err != nil {
			return AgyDelegateResult{}, err
		}
		if !skipTurn {
			if oc, stopped := d.stopBeforeTurn(ctx, &r, job, res); stopped {
				return oc.out, oc.err
			}
			if job, err = d.prepareJobTurn(&r); err != nil {
				return AgyDelegateResult{}, err
			}
			var oc turnOutcome
			res, oc = d.runJobTurn(ctx, &r, job)
			if oc.done {
				return oc.out, oc.err
			}
			if !oc.verify {
				continue
			}
		}
		skipTurn = false
		if out, done, err := d.runJobVerify(ctx, &r, job, res); done {
			return out, err
		}
	}
}

// prepareJobTurn 은 strict 면 기록된 세션에 먼저 다시 붙고(그동안 단계는 reconnecting), 붙은 뒤에야
// 시도 횟수를 올린다. 재연결에 실패하면 턴을 쓰지 않고 작업을 interrupted 로 둔다.
func (d *Dispatcher) prepareJobTurn(r *jobRun) (board.TaskJob, error) {
	t := &r.t
	if r.strict {
		reason := "기록된 런타임 세션이 없어 같은 맥락으로 이어갈 수 없음"
		err := fmt.Errorf("%s: %s", t.taskID, reason)
		if t.sid != "" {
			_, _ = d.Board.UpdateOwnedJob(t.taskID, runnerID, func(task *board.Task) error {
				task.Job.Phase = board.JobReconnecting
				return nil
			})
			err = r.pool.Reconnect(t.cwd, t.sid)
			reason = "런타임 세션 재연결 실패"
		}
		if err != nil {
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
func (d *Dispatcher) runJobTurn(ctx context.Context, r *jobRun, job board.TaskJob) (acp.TurnResult, turnOutcome) {
	t := &r.t
	prompt := r.prompt
	if job.UntilDone {
		prompt = withDoneContract(prompt)
	}
	res, err := r.pool.PromptNotify(ctx, t.cwd, prompt, t.sid, t.mode, t.model, func(sid string) {
		// 턴 시작 전에 세션 ID 를 기록해, 실행 중에도 작업 ID 로 ACP 세션을 찾을 수 있게 한다(#58).
		// 첫 턴이 오류로 끊겨도 재시도가 같은 세션에 다시 붙도록 여기서 바로 기억한다(#67).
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
	if t.sessionName != "" {
		_, _ = d.Board.UpsertSession(t.sessionName, r.agentID, res.SessionID, t.cwd, t.mode, t.model)
	}
	done := hasDoneMarker(res.Response)
	if job.UntilDone {
		res.Response = stripDoneMarker(res.Response)
	}
	switch {
	case res.StopReason == "cancelled" && deadlineHit(ctx):
		return res, d.suspendJob(r, job, res, "실행 시간 상한에 걸려 턴을 멈춤", board.JobSuspended)
	case res.StopReason == "cancelled":
		out, err := d.closeJob(r, res, "canceled", res.Response, nil) // 취소는 성공 완료와 구분한다(#59)
		return res, turnOutcome{done: true, out: out, err: err}
	case job.UntilDone && !done:
		return res, d.continueUntilDone(r, job, res) // 완료 표시가 없으면 verify 를 돌리지 않고 이어 간다
	case job.Verify != "":
		return res, turnOutcome{verify: true}
	case !job.UntilDone && strings.TrimSpace(res.Response) == "":
		out, err := d.closeJob(r, res, "input-required", "(빈 응답: 완료 여부를 확인해야 함)", func(j *board.TaskJob) {
			j.Phase, j.LastError = board.JobInterrupted, "빈 응답"
		})
		return res, turnOutcome{done: true, out: out, err: err}
	}
	out, err := d.closeJob(r, res, "completed", res.Response, func(j *board.TaskJob) { j.LastError = "" })
	return res, turnOutcome{done: true, out: out, err: err}
}

// runJobVerify 는 완료 조건을 검사한다. 실패하고 시도가 남았으면 다음 턴 프롬프트를 준비한다.
func (d *Dispatcher) runJobVerify(ctx context.Context, r *jobRun, job board.TaskJob, res acp.TurnResult) (AgyDelegateResult, bool, error) {
	out, verr := d.verifyJob(ctx, r.t.taskID, r.t.cwd, job.Verify)
	switch {
	case errors.Is(verr, board.ErrJobClosed) || errors.Is(verr, board.ErrNotJobOwner):
		return agyResult(r.agentID, r.t, res, verr.Error()), true, nil
	case verr == nil:
		res2, err := d.closeJob(r, res, "completed", res.Response+"\n\n완료 조건 검증 통과: "+job.Verify, func(j *board.TaskJob) {
			j.Verified, j.LastError = true, ""
		})
		return res2, true, err
	case deadlineHit(ctx):
		oc := d.suspendJob(r, job, res, "완료 조건 검증 중 실행 시간 상한에 걸림", board.JobVerifying)
		return oc.out, true, oc.err
	case ctx.Err() != nil:
		res2, err := d.closeJob(r, res, "canceled", "완료 조건 검증 중 취소됨", nil)
		return res2, true, err
	case job.Attempts >= job.MaxAttempts:
		reason := fmt.Sprintf("완료 조건 검증 실패(%d/%d회): %s\n%s", job.Attempts, job.MaxAttempts, job.Verify, out)
		res2, _ := d.closeJob(r, res, "failed", res.Response+"\n\n"+reason, nil)
		return res2, true, fmt.Errorf("%s", reason)
	}
	r.prompt = verifyRetryPrompt(r.t.prompt, job.Verify, out)
	r.strict = r.strict || r.t.sid != ""
	return AgyDelegateResult{}, false, nil
}

// closeJob 은 소유자를 확인하고 작업을 state 로 닫는다. 소유권을 잃었으면 경고만 남긴다.
func (d *Dispatcher) closeJob(r *jobRun, res acp.TurnResult, state, content string, mut func(*board.TaskJob)) (AgyDelegateResult, error) {
	out := agyResult(r.agentID, r.t, res, "")
	if state == "canceled" && strings.TrimSpace(content) == "" {
		content = "(취소됨: 응답 없음)"
	}
	if err := d.Board.FinishOwnedJob(r.t.taskID, runnerID, r.agentID, r.t.from, content, state, res.SessionID, mut); err != nil {
		out.BoardWarning = err.Error()
	}
	return out, nil
}

func agyResult(agentID string, t agyTurn, res acp.TurnResult, warning string) AgyDelegateResult {
	return AgyDelegateResult{
		Agent: agentID, Protocol: agyProtocol, SessionID: res.SessionID, SessionName: t.sessionName,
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
		t.Job.Phase = board.JobRunning
		t.State = "working"
		return nil
	})
	if err != nil {
		return board.TaskJob{}, err
	}
	return *t.Job, nil
}
