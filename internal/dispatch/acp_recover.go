package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/claude"
)

// leaseRenewWindow 안으로 리스 만료가 다가오면 hold_lease 작업이 지휘자 리스를 갱신한다
const leaseRenewWindow = 10 * time.Minute

// RecoverReport 는 RecoverJobs·WatchJobs 결과다
type RecoverReport struct {
	Resumed     []string `json:"resumed"`
	Interrupted []string `json:"interrupted"`
	Scheduled   []string `json:"scheduled,omitempty"`
}

// RecoverJobs 는 실행 프로세스가 사라진 ACP 작업을 넘겨받는다. resume=session 이면 백그라운드에서
// 같은 세션에 다시 붙어 같은 작업 ID 로 잇고(검증 단계에서 멈췄으면 검증부터), 이어갈 수 없으면
// input-required 로 두고 사유를 남긴다(#60). 재연결은 백그라운드에서 하므로 서버 기동을 막지 않는다.
func (d *Dispatcher) RecoverJobs() (RecoverReport, error) {
	rep := RecoverReport{Resumed: []string{}, Interrupted: []string{}}
	claimed, err := d.Board.ClaimOrphanJobs(runnerID, os.Getpid(), orphanJob)
	if err != nil {
		return rep, err
	}
	for _, t := range claimed {
		if reason := d.resumeJob(t); reason != "" {
			if d.recoverByFallback(t, "실행 프로세스가 중단됨. "+reason) {
				rep.Resumed = append(rep.Resumed, t.TaskID)
				continue
			}
			d.interruptJob(t.TaskID, "실행 프로세스가 중단됨. "+reason)
			rep.Interrupted = append(rep.Interrupted, t.TaskID)
			continue
		}
		rep.Resumed = append(rep.Resumed, t.TaskID)
	}
	return rep, nil
}

// orphanJob 은 작업을 실행하던 프로세스가 사라졌는지 본다. 살아 있는 프로세스의 작업은 하트비트가
// 늦어도 넘겨받지 않는다. 같은 PID 인데 runner 가 다르면 재시작 전 프로세스다.
func orphanJob(t board.Task) bool {
	if t.Job.NotBefore > float64(time.Now().UnixNano())/1e9 {
		return false // 사용량 한도가 풀릴 때까지 기다린다(#82)
	}
	pid := t.Job.RunnerPID
	if pid <= 0 || pid == os.Getpid() {
		return true
	}
	err := syscall.Kill(pid, 0)
	return err != nil && !errors.Is(err, syscall.EPERM)
}

// resumeJob 은 재개를 백그라운드로 시작하고, 시작할 수 없으면 그 사유를 돌려준다
func (d *Dispatcher) resumeJob(t board.Task) string {
	j := t.Job
	verifyFirst := j.Phase == board.JobVerifying && j.Verify != "" && j.VerifyRuns < j.MaxAttempts
	settling := j.Phase == board.JobSettling && j.Settlement != nil
	fresh := j.FreshResume && t.SessionRef == "" // 세션이 생기기 전에 한도로 보류한 작업은 새로 시작한다
	// 세션 ID 없이 끊겨도 작업 폴더에 결과가 남았으면 같은 checkout 에서 새 세션으로 다시 시작한다(#99).
	// 남긴 것도 없으면 처음부터 다시 해 봐야 같으므로 사람 확인으로 넘긴다.
	restart := !settling && !verifyFirst && !fresh && t.SessionRef == "" && checkoutHasWork(j.Cwd)
	switch {
	case j.Resume != board.ResumeSession:
		return "재개 정책이 manual 이라 자동으로 다시 실행하지 않음"
	case !settling && !verifyFirst && !fresh && t.SessionRef == "" && !restart:
		return "런타임 세션 ID 가 기록되지 않아 재연결할 수 없음"
	case !settling && !verifyFirst && j.Attempts >= j.MaxAttempts:
		return fmt.Sprintf("시도 횟수 %d/%d 를 모두 씀", j.Attempts, j.MaxAttempts)
	}
	backend, mode, err := d.backendFor(j.Agent, *j)
	if err != nil {
		return err.Error()
	}
	prompt := resumePrompt(j.Prompt)
	if restart {
		note, nerr := writeResumeNote(j.Cwd, t.TaskID, j.Prompt, j.LastError)
		if nerr != nil {
			return "이어받기용 요약을 남기지 못함: " + nerr.Error()
		}
		prompt = resumeNotePrompt(note, j.Prompt)
	}
	sid := t.SessionRef
	newSession := false
	if restart {
		if _, ok := backend.(claudeBackend); ok {
			// Claude 는 첫 턴 전에 죽으면 세션 ID 가 없다. 새 세션 ID 를 미리 정해 저장하고 --session-id 로 시작한다(#99).
			if sid, err = claude.NewSessionID(); err != nil {
				return "새 세션 ID 를 만들지 못함: " + err.Error()
			}
			newSession = true
			if _, uerr := d.Board.UpdateOwnedJob(t.TaskID, runnerID, func(task *board.Task) error {
				task.SessionRef = sid
				return nil
			}); uerr != nil {
				return "새 세션 ID 를 기록하지 못함: " + uerr.Error()
			}
		}
	}
	r := jobRun{
		agentID: j.Agent, backend: backend, prompt: prompt, verifyFirst: verifyFirst, strict: !fresh && !restart,
		t: agyTurn{
			from: t.Creator, cwd: j.Cwd, prompt: j.Prompt, sid: sid, newSession: newSession,
			sessionName: j.SessionName, mode: mode, model: j.Model, taskID: t.TaskID,
		},
	}
	d.goAsync(func(ctx context.Context) { _, _ = d.runJob(ctx, r) })
	return ""
}

// resumeNoteName 은 이어받기용 요약 파일 이름이다
func resumeNoteName(taskID string) string { return ".dok3-resume-" + taskID + ".md" }

// writeResumeNote 는 세션 없이 끊긴 작업의 이어받기용 요약을 작업 폴더에 남긴다(#99).
// 실행 프로세스가 사라진 뒤에도 새 세션이 무엇을 하던 중이었는지 알 수 있게 한다.
func writeResumeNote(cwd, taskID, prompt, lastError string) (string, error) {
	if cwd == "" {
		return "", fmt.Errorf("작업 폴더가 없음")
	}
	name := resumeNoteName(taskID)
	body := "# 이어받기용 요약\n\n작업 ID: " + taskID + "\n\n## 중단 사유\n\n" + lastError + "\n\n" + "## 원래 요청\n\n" + prompt + "\n"
	if err := os.WriteFile(filepath.Join(cwd, name), []byte(body), 0o644); err != nil {
		return "", err
	}
	return name, nil
}

// resumeNotePrompt 는 이어받기용 요약을 먼저 읽고 이어서 하라는 프롬프트를 만든다
func resumeNotePrompt(note, original string) string {
	return "이 작업은 실행 프로세스가 첫 턴을 끝내기 전에 중단됐다. 같은 작업 폴더에 남은 변경과 `" + note + "` 를 먼저 읽고, " +
		"이미 끝낸 부분은 반복하지 말고 남은 부분만 이어서 완료하라.\n\n원래 요청:\n\n" + original
}

// checkoutHasWork 는 작업 폴더에 커밋하지 않은 변경이 남았는지 본다. git 이 아니면 남은 것이 없다고 본다.
func checkoutHasWork(cwd string) bool {
	if cwd == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", cwd, "status", "--short").CombinedOutput()
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) != ""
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
		d.notifyTask(nil, task, "input-required", reason)
		d.triggerSchedule()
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
