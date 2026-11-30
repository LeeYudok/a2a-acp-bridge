package dispatch

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/LeeYudok/dok3-orchestrator/internal/acp"
	"github.com/LeeYudok/dok3-orchestrator/internal/board"
)

const (
	defaultJobAttempts = 3
	maxJobAttempts     = 10
	verifyTimeout      = 10 * time.Minute
	verifyOutputLimit  = 4000
)

// runnerID 는 이 프로세스를 다른 실행(재시작 전 프로세스 포함)과 구분한다
var runnerID = fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())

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
	if !boolArg(args, "async", false) {
		return d.runACPJob(ctx, agentID, pool, t, t.prompt)
	}
	d.goAsync(func(actx context.Context) { _, _ = d.runACPJob(actx, agentID, pool, t, t.prompt) })
	return AgyDelegateResult{
		Agent: agentID, Protocol: agyProtocol, SessionID: t.sid, SessionName: t.sessionName,
		TaskID: t.taskID, StopReason: "queued", ToolCalls: []string{}, Async: true,
	}, nil
}

func jobSpec(agentID string, args map[string]any) (board.TaskJob, error) {
	resume := strArg(args, "resume", board.ResumeManual)
	if resume != board.ResumeManual && resume != board.ResumeSession {
		return board.TaskJob{}, fmt.Errorf("resume 은 %s 또는 %s 이어야 합니다: %q", board.ResumeManual, board.ResumeSession, resume)
	}
	attempts := defaultJobAttempts
	if v, ok := args["max_attempts"].(float64); ok {
		attempts = int(v)
	}
	if attempts < 1 || attempts > maxJobAttempts {
		return board.TaskJob{}, fmt.Errorf("max_attempts 는 1~%d 이어야 합니다: %d", maxJobAttempts, attempts)
	}
	return board.TaskJob{
		Agent: agentID, Verify: strArg(args, "verify", ""), Resume: resume, HoldLease: boolArg(args, "hold_lease", false),
		Phase: board.JobRunning, MaxAttempts: attempts, Runner: runnerID, RunnerPID: os.Getpid(),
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

// runACPJob 은 완료 조건을 만족할 때까지 턴을 실행한다. 검증이 실패하면 출력을 붙여 같은 세션에서 다시 시도한다.
func (d *Dispatcher) runACPJob(ctx context.Context, agentID string, pool *acp.SessionPool, t agyTurn, prompt string) (AgyDelegateResult, error) {
	stop := d.keepJobAlive(ctx, t.taskID, t.from)
	defer stop()
	release, err := d.guardCheckout(t.cwd, t.from, agentID, t.prompt, t.taskID, t.sid)
	if err != nil {
		return AgyDelegateResult{}, err
	}
	defer release()
	for {
		job, err := d.beginJobAttempt(t.taskID)
		if err != nil {
			return AgyDelegateResult{}, err
		}
		res, err := pool.PromptNotify(ctx, t.cwd, prompt, t.sid, t.mode, t.model, func(sid string) {
			// 턴 시작 전에 세션 ID 를 기록해, 실행 중에도 작업 ID 로 ACP 세션을 찾을 수 있게 한다(#58).
			_, _ = d.Board.UpsertTask(t.from, agentID, t.prompt, "", t.taskID, sid)
		})
		if err != nil {
			_, _ = d.Board.FailDelegation(agentID, t.from, "실행 오류: "+err.Error(), t.taskID, t.sid)
			return AgyDelegateResult{}, err
		}
		t.sid = res.SessionID
		if t.sessionName != "" {
			_, _ = d.Board.UpsertSession(t.sessionName, agentID, res.SessionID, t.cwd, t.mode, t.model)
		}
		if res.StopReason == "cancelled" || job.Verify == "" {
			return d.finishACPJob(agentID, t, res, "")
		}
		out, verr := d.verifyJob(ctx, t.taskID, t.cwd, job.Verify)
		if verr == nil {
			return d.finishACPJob(agentID, t, res, "\n\n완료 조건 검증 통과: "+job.Verify)
		}
		if job.Attempts >= job.MaxAttempts || ctx.Err() != nil {
			reason := fmt.Sprintf("완료 조건 검증 실패(%d/%d회): %s\n%s", job.Attempts, job.MaxAttempts, job.Verify, out)
			_, _ = d.Board.FailDelegation(agentID, t.from, res.Response+"\n\n"+reason, t.taskID, t.sid)
			return agyResult(agentID, t, res, ""), fmt.Errorf("%s", reason)
		}
		prompt = verifyRetryPrompt(t.prompt, job.Verify, out)
	}
}

func (d *Dispatcher) finishACPJob(agentID string, t agyTurn, res acp.TurnResult, note string) (AgyDelegateResult, error) {
	finish := d.Board.CompleteDelegation
	if res.StopReason == "cancelled" {
		finish = d.Board.CancelDelegation // 취소된 턴은 성공 완료와 구분한다(#59)
	}
	warning := ""
	if _, err := finish(agentID, t.from, res.Response+note, t.taskID, res.SessionID); err != nil {
		warning = err.Error()
	}
	return agyResult(agentID, t, res, warning), nil
}

func agyResult(agentID string, t agyTurn, res acp.TurnResult, warning string) AgyDelegateResult {
	return AgyDelegateResult{
		Agent: agentID, Protocol: agyProtocol, SessionID: res.SessionID, SessionName: t.sessionName,
		TaskID: t.taskID, BoardWarning: warning, Response: res.Response, ToolCalls: res.ToolCalls,
		StopReason: res.StopReason, ReusedProcess: res.ReusedProcess,
	}
}

// beginJobAttempt 는 시도 횟수를 올리고 이 프로세스를 실행 주체로 기록한다
func (d *Dispatcher) beginJobAttempt(taskID string) (board.TaskJob, error) {
	t, err := d.Board.UpdateTaskJob(taskID, nil, func(t *board.Task) error {
		t.Job.Attempts++
		t.Job.Phase = board.JobRunning
		t.Job.Runner, t.Job.RunnerPID = runnerID, os.Getpid()
		t.State = "working"
		return nil
	})
	if err != nil {
		return board.TaskJob{}, err
	}
	return *t.Job, nil
}

// verifyJob 은 작업 폴더에서 완료 조건 명령을 실행하고 출력 끝부분을 돌려준다
func (d *Dispatcher) verifyJob(ctx context.Context, taskID, cwd, command string) (string, error) {
	_, _ = d.Board.UpdateTaskJob(taskID, nil, func(t *board.Task) error {
		t.Job.Phase = board.JobVerifying
		return nil
	})
	vctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	cmd := exec.CommandContext(vctx, "sh", "-c", command)
	cmd.Dir = cwd
	raw, err := cmd.CombinedOutput()
	out := string(raw)
	if len(out) > verifyOutputLimit {
		out = out[len(out)-verifyOutputLimit:]
	}
	if err != nil {
		_, _ = d.Board.UpdateTaskJob(taskID, nil, func(t *board.Task) error {
			t.Job.LastError = "verify: " + err.Error()
			return nil
		})
	}
	return out, err
}

func verifyRetryPrompt(original, command, output string) string {
	return fmt.Sprintf("완료 조건 검증 명령 `%s` 이 실패했다. 출력 끝부분:\n\n%s\n\n이 명령이 통과하도록 작업을 마저 고쳐라. 원래 요청:\n\n%s", command, output, original)
}
