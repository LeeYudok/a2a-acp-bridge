package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/LeeYudok/dok3-orchestrator/internal/acp"
	"github.com/LeeYudok/dok3-orchestrator/internal/agents"
	"github.com/LeeYudok/dok3-orchestrator/internal/board"
)

// leaseRenewWindow 안으로 리스 만료가 다가오면 hold_lease 작업이 지휘자 리스를 갱신한다
const leaseRenewWindow = 10 * time.Minute

// RecoverReport 는 RecoverJobs 결과다
type RecoverReport struct {
	Resumed     []string `json:"resumed"`
	Interrupted []string `json:"interrupted"`
}

// RecoverJobs 는 실행 프로세스를 잃은 ACP 작업을 넘겨받는다. resume=session 이고 런타임 세션에 다시
// 붙으면 같은 작업 ID 로 이어서 실행하고, 그렇지 않으면 input-required 로 두고 사유를 남긴다(#60).
// 재개된 작업은 백그라운드에서 돌고 Close 가 끝날 때까지 기다린다.
func (d *Dispatcher) RecoverJobs() (RecoverReport, error) {
	rep := RecoverReport{Resumed: []string{}, Interrupted: []string{}}
	claimed, err := d.Board.ClaimOrphanJobs(runnerID, os.Getpid(), orphanJob)
	if err != nil {
		return rep, err
	}
	for _, t := range claimed {
		if reason := d.resumeJob(t); reason != "" {
			d.interruptJob(t.TaskID, reason)
			rep.Interrupted = append(rep.Interrupted, t.TaskID)
			continue
		}
		rep.Resumed = append(rep.Resumed, t.TaskID)
	}
	return rep, nil
}

// orphanJob 은 작업을 실행하던 프로세스가 없거나 하트비트가 끊긴 지 오래됐는지 본다
func orphanJob(t board.Task) bool {
	age := float64(time.Now().UnixNano())/1e9 - t.UpdatedAt
	if age > board.DefaultPoolStaleAfter.Seconds() {
		return true
	}
	pid := t.Job.RunnerPID
	if pid <= 0 || pid == os.Getpid() {
		return true // 같은 PID 인데 runner 가 다르면 재시작 전 프로세스다
	}
	err := syscall.Kill(pid, 0)
	return err != nil && !errors.Is(err, syscall.EPERM)
}

// resumeJob 은 재개를 시작하고, 재개할 수 없으면 그 사유를 돌려준다
func (d *Dispatcher) resumeJob(t board.Task) string {
	j := t.Job
	switch {
	case j.Resume != board.ResumeSession:
		return "실행 프로세스가 중단됨. 재개 정책이 manual 이라 자동으로 다시 실행하지 않음"
	case t.SessionRef == "":
		return "실행 프로세스가 중단됨. 런타임 세션 ID 가 기록되지 않아 재연결할 수 없음"
	case j.Attempts >= j.MaxAttempts:
		return fmt.Sprintf("실행 프로세스가 중단됨. 시도 횟수 %d/%d 를 모두 씀", j.Attempts, j.MaxAttempts)
	}
	pool, err := d.acpPoolFor(j.Agent)
	if err != nil {
		return "실행 프로세스가 중단됨. " + err.Error()
	}
	_, _ = d.Board.UpdateTaskJob(t.TaskID, nil, func(t *board.Task) error {
		t.Job.Phase = board.JobReconnecting
		return nil
	})
	if err := pool.Reconnect(j.Cwd, t.SessionRef); err != nil {
		return "실행 프로세스가 중단됨. 런타임 세션 재연결 실패: " + err.Error()
	}
	turn := agyTurn{
		from: t.Creator, cwd: j.Cwd, prompt: j.Prompt, sid: t.SessionRef,
		sessionName: j.SessionName, mode: j.Mode, model: j.Model, taskID: t.TaskID,
	}
	d.goAsync(func(ctx context.Context) { _, _ = d.runACPJob(ctx, j.Agent, pool, turn, resumePrompt(j.Prompt)) })
	return ""
}

func (d *Dispatcher) acpPoolFor(agentID string) (*acp.SessionPool, error) {
	if agentID == "agy" {
		return d.pool()
	}
	card, ok := agents.Find(agentID)
	if !ok || card.Executor == nil || card.Executor.Type != "acp" {
		return nil, fmt.Errorf("ACP 에이전트 %q 를 찾을 수 없음", agentID)
	}
	return d.getExtraPool(card), nil
}

// interruptJob 은 자동으로 이어갈 수 없는 작업을 사람이 확인할 상태로 둔다
func (d *Dispatcher) interruptJob(taskID, reason string) {
	_, _ = d.Board.UpdateTaskJob(taskID, nil, func(t *board.Task) error {
		t.State = "input-required"
		t.Job.Phase = board.JobInterrupted
		t.Job.LastError = reason
		return nil
	})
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
