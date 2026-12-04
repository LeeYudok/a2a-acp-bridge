package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// leaseRenewWindow 안으로 리스 만료가 다가오면 hold_lease 작업이 지휘자 리스를 갱신한다
const leaseRenewWindow = 10 * time.Minute

// RecoverReport 는 RecoverJobs 결과다
type RecoverReport struct {
	Resumed     []string `json:"resumed"`
	Interrupted []string `json:"interrupted"`
}

// RecoverJobs 는 실행 프로세스가 사라졌거나 stale 상태인 작업을 넘겨받는다(#60·#100).
// resume=session 이면 백그라운드에서 같은 세션에 다시 붙어 같은 작업 ID 로 잇고(검증 단계에서 멈췄으면 검증부터),
// 현재 에이전트가 쿨다운 중이면 생존 대체 에이전트로 넘기거나 가장 빠른 쿨다운 해제 시각까지 보류한다.
// 이어갈 수 없으면 input-required 로 두고 사유를 남기며 알림을 보낸다.
func (d *Dispatcher) RecoverJobs() (RecoverReport, error) {
	rep := RecoverReport{Resumed: []string{}, Interrupted: []string{}}
	staleCutoff, _ := d.Board.StaleCutoff()
	claimed, err := d.Board.ClaimOrphanJobs(runnerID, os.Getpid(), func(t board.Task) bool {
		return d.isOrphanOrStale(t, staleCutoff)
	})
	if err != nil {
		return rep, err
	}
	for _, t := range claimed {
		d.recoverClaimedTask(t, &rep)
	}
	d.reapStaleJobless(staleCutoff, &rep)
	return rep, nil
}

func (d *Dispatcher) recoverClaimedTask(t board.Task, rep *RecoverReport) {
	j := t.Job
	if d.Board.CooldownUntil(j.Agent) > 0 && len(j.Fallback) > 0 {
		if d.recoverByFallback(t, j.Agent+" 사용량 한도(쿨다운) 중 — 생존 에이전트로 재개") {
			rep.Resumed = append(rep.Resumed, t.TaskID)
			return
		}
		if d.resuspendForCooldown(t, j.Agent+" 및 대체 에이전트가 모두 사용량 한도 대기 중") {
			return
		}
	}
	reason := d.resumeJob(t)
	if reason == "" {
		rep.Resumed = append(rep.Resumed, t.TaskID)
		return
	}
	if d.recoverByFallback(t, "실행 프로세스가 중단됨. "+reason) {
		rep.Resumed = append(rep.Resumed, t.TaskID)
		return
	}
	if j.Resume == board.ResumeSession && d.resuspendForCooldown(t, "실행 프로세스가 중단됨. "+reason) {
		return
	}
	d.interruptJob(t.TaskID, "실행 프로세스가 중단됨. "+reason)
	rep.Interrupted = append(rep.Interrupted, t.TaskID)
}

func (d *Dispatcher) reapStaleJobless(staleCutoff float64, rep *RecoverReport) {
	reason := "하트비트 없이 stale 상태가 지속되어 복구 불가로 확인 필요(input-required) 전이됨(#100)"
	reaped, err := d.Board.ReapStaleTasksWithoutJob(staleCutoff, reason)
	if err != nil {
		return
	}
	for _, t := range reaped {
		d.notifyCoordinatorOnFinish(t.TaskID, t.Assignee, t.Creator, "input-required", reason)
		d.notifyTask(nil, t, "input-required", reason)
		rep.Interrupted = append(rep.Interrupted, t.TaskID)
	}
}

// isOrphanOrStale 은 작업을 실행하던 프로세스가 사라졌거나 하트비트가 끊겨 stale 이 됐는지 본다(#60·#100).
// 이 프로세스에서 현재 실행 중인 작업(isActiveJob)과 아직 쿨다운 대기 중인 작업(NotBefore)은 넘겨받지 않는다.
func (d *Dispatcher) isOrphanOrStale(t board.Task, staleCutoff float64) bool {
	if d.isActiveJob(t.TaskID) {
		return false
	}
	if t.Job.NotBefore > float64(time.Now().UnixNano())/1e9 {
		return false // 사용량 한도가 풀릴 때까지 기다린다(#82)
	}
	if t.Job.Runner == "" || t.Job.RunnerPID <= 0 {
		return true
	}
	if t.Job.Runner == runnerID {
		return t.UpdatedAt <= staleCutoff
	}
	if t.Job.RunnerPID == os.Getpid() {
		return true
	}
	err := syscall.Kill(t.Job.RunnerPID, 0)
	if err != nil && !errors.Is(err, syscall.EPERM) {
		return true
	}
	return t.UpdatedAt <= staleCutoff
}

// resuspendForCooldown 은 남은 후보가 모두 쿨다운 중이면 가장 빠른 해제 시각까지 작업을 보류한다(#100).
func (d *Dispatcher) resuspendForCooldown(t board.Task, reason string) bool {
	j := t.Job
	if j == nil || j.Resume != board.ResumeSession || j.QuotaWaits >= maxQuotaWaits {
		return false
	}
	until := d.earliestCandidateCooldown(j.Agent, j.Fallback)
	if until <= 0 {
		return false
	}
	task, err := d.Board.UpdateOwnedJob(t.TaskID, runnerID, func(task *board.Task) error {
		task.Job.Phase = board.JobSuspended
		task.Job.NotBefore = until
		task.Job.FreshResume = task.SessionRef == ""
		task.Job.QuotaWaits++
		task.Job.Runner, task.Job.RunnerPID = "", 0
		task.Job.LastError = "보류: " + reason + " — " + time.Unix(int64(until), 0).Format("2006-01-02 15:04:05") + " 이후 다시 시도"
		return nil
	})
	if err != nil {
		return false
	}
	d.notifyTask(nil, task, "suspended", task.Job.LastError)
	return true
}

// resumeJob 은 재개를 백그라운드로 시작하고, 시작할 수 없으면 그 사유를 돌려준다
func (d *Dispatcher) resumeJob(t board.Task) string {
	j := t.Job
	verifyFirst := j.Phase == board.JobVerifying && j.Verify != "" && j.VerifyRuns < j.MaxAttempts
	settling := j.Phase == board.JobSettling && j.Settlement != nil
	fresh := j.FreshResume && t.SessionRef == "" // 세션이 생기기 전에 한도로 보류한 작업은 새로 시작한다
	switch {
	case j.Resume != board.ResumeSession:
		return "재개 정책이 manual 이라 자동으로 다시 실행하지 않음"
	case !settling && !verifyFirst && !fresh && t.SessionRef == "":
		return "런타임 세션 ID 가 기록되지 않아 재연결할 수 없음"
	case !settling && !verifyFirst && j.Attempts >= j.MaxAttempts:
		return fmt.Sprintf("시도 횟수 %d/%d 를 모두 씀", j.Attempts, j.MaxAttempts)
	}
	backend, mode, err := d.backendFor(j.Agent, *j)
	if err != nil {
		return err.Error()
	}
	r := jobRun{
		agentID: j.Agent, backend: backend, prompt: resumePrompt(j.Prompt), verifyFirst: verifyFirst, strict: !fresh,
		t: agyTurn{
			from: t.Creator, cwd: j.Cwd, prompt: j.Prompt, sid: t.SessionRef,
			sessionName: j.SessionName, mode: mode, model: j.Model, taskID: t.TaskID,
		},
	}
	d.goAsyncJob(t.TaskID, func(ctx context.Context) { _, _ = d.runJob(ctx, r) })
	return ""
}

// interruptJob 은 자동으로 이어갈 수 없는 작업을 사람이 확인할 상태로 둔다
func (d *Dispatcher) interruptJob(taskID, reason string) {
	task, err := d.Board.UpdateOwnedJob(taskID, runnerID, func(t *board.Task) error {
		t.State = "input-required"
		t.Job.Phase = board.JobInterrupted
		t.Job.LastError = reason
		return nil
	})
	if err == nil {
		d.notifyCoordinatorOnFinish(task.TaskID, task.Assignee, task.Creator, "input-required", reason)
		d.notifyTask(nil, task, "input-required", reason)
	}
}

func resumePrompt(original string) string {
	return "이 작업은 오케스트레이터 재시작으로 중단됐다. 이 세션의 이전 진행 내용과 작업 폴더 상태를 먼저 확인하라. " +
		"이미 끝낸 단계는 반복하지 말고 남은 부분만 이어서 완료하라.\n\n원래 요청:\n\n" + original
}

// keepJobAlive 는 하트비트를 갱신하고, hold_lease 작업이면 위임한 지휘자의 리스를 만료 전에 갱신한다
func (d *Dispatcher) keepJobAlive(ctx context.Context, taskID, from string) func() {
	hold := false
	if t, err := d.Board.GetTask(taskID); err == nil && t.Job != nil {
		hold = t.Job.HoldLease
	}
	return runHeartbeat(ctx, board.PoolHeartbeatInterval, func() {
		_ = d.Board.TouchDelegation(taskID)
		if hold {
			d.renewLeaseFor(from)
		}
	})
}

func (d *Dispatcher) renewLeaseFor(agentID string) {
	lease, err := d.Board.GetCoordinator()
	if err != nil || lease == nil || lease.Leader != agentID || lease.HandedOffTo != "" {
		return
	}
	left := lease.LeaseUntil - float64(time.Now().UnixNano())/1e9
	if left > 0 && left < leaseRenewWindow.Seconds() {
		_, _ = d.Board.RenewCoordinator(agentID, lease.Term, board.DefaultLeaseTTL)
	}
}
