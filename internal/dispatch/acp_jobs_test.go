package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3-orchestrator/internal/acp/acptest"
	"github.com/LeeYudok/dok3-orchestrator/internal/board"
)

func mustTask(t *testing.T, d *Dispatcher, id string) board.Task {
	t.Helper()
	task, err := d.Board.GetTask(id)
	if err != nil {
		t.Fatalf("작업 조회 실패: %v", err)
	}
	return task
}

func TestACPJobRetriesUntilVerifyPasses(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	r, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{
		"prompt": "고쳐", "verify": "test -f marker || { touch marker; exit 1; }",
	})
	if err != nil {
		t.Fatalf("위임 실패: %v", err)
	}
	task := mustTask(t, d, r.(AgyDelegateResult).TaskID)
	if task.State != "completed" || task.Job.Attempts != 2 || task.Job.Phase != board.JobDone {
		t.Fatalf("상태 = %s/%d/%s, 원하는 값 completed/2/done", task.State, task.Job.Attempts, task.Job.Phase)
	}
}

func TestACPJobFailsWhenVerifyExhaustsAttempts(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	r, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{
		"prompt": "고쳐", "verify": "echo 아직; exit 1", "max_attempts": float64(2), "async": true,
	})
	if err != nil {
		t.Fatalf("위임 실패: %v", err)
	}
	d.Wait()
	task := mustTask(t, d, r.(AgyDelegateResult).TaskID)
	last := task.Messages[len(task.Messages)-1].Content
	if task.State != "failed" || task.Job.Attempts != 2 || !strings.Contains(last, "아직") {
		t.Fatalf("상태 = %s/%d, 마지막 응답 %q", task.State, task.Job.Attempts, last)
	}
}

func TestAsyncACPJobSurvivesRequestCancel(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	ctx, cancel := context.WithCancel(context.Background())
	r, err := d.CallTool(ctx, "acp_delegate_to_agy", map[string]any{"prompt": "비동기", "async": true})
	cancel()
	if err != nil {
		t.Fatalf("위임 실패: %v", err)
	}
	d.Wait()
	if s := mustTask(t, d, r.(AgyDelegateResult).TaskID).State; s != "completed" {
		t.Fatalf("요청 취소 뒤 상태 = %s, 원하는 값 completed", s)
	}
}

// deadPID 는 이미 끝난 자식 프로세스의 PID 를 돌려준다
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatalf("true 실행 실패: %v", err)
	}
	return cmd.Process.Pid
}

// seedOrphan 은 다른 프로세스가 실행하다 사라진 working 작업을 보드에 만든다
func seedOrphan(t *testing.T, d *Dispatcher, resume, session string, pid int) string {
	t.Helper()
	msg, err := d.Board.StartDelegation("claude", "agy", "원래 요청", session, nil)
	if err != nil {
		t.Fatalf("작업 생성 실패: %v", err)
	}
	spec := board.TaskJob{
		Agent: "agy", Prompt: "원래 요청", Cwd: t.TempDir(), Resume: resume, Phase: board.JobRunning,
		Attempts: 1, MaxAttempts: 3, Runner: "old-runner", RunnerPID: pid,
	}
	if _, err := d.Board.UpdateTaskJob(msg.TaskID, &spec, nil); err != nil {
		t.Fatalf("작업 명세 저장 실패: %v", err)
	}
	return msg.TaskID
}

func TestRecoverJobsResumesSessionInSameTask(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	id := seedOrphan(t, d, board.ResumeSession, "sess-old", deadPID(t))
	rep, err := d.RecoverJobs()
	if err != nil || len(rep.Resumed) != 1 || rep.Resumed[0] != id {
		t.Fatalf("RecoverJobs = %+v, %v", rep, err)
	}
	d.Wait()
	task := mustTask(t, d, id)
	if task.State != "completed" || task.SessionRef != "sess-old" || task.Job.Attempts != 2 {
		t.Fatalf("재개 결과 = %s/%s/%d, 원하는 값 completed/sess-old/2", task.State, task.SessionRef, task.Job.Attempts)
	}
	if again, _ := d.RecoverJobs(); len(again.Resumed)+len(again.Interrupted) != 0 {
		t.Fatalf("끝난 작업을 다시 넘겨받음: %+v", again)
	}
}

func TestRecoverJobsMarksUnrecoverable(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	gone := seedOrphan(t, d, board.ResumeSession, acptest.RejectLoad+"x", deadPID(t))
	manual := seedOrphan(t, d, board.ResumeManual, "sess-old", deadPID(t))
	rep, err := d.RecoverJobs()
	if err != nil || len(rep.Interrupted) != 1 || rep.Interrupted[0] != manual {
		t.Fatalf("RecoverJobs = %+v, %v", rep, err)
	}
	d.Wait() // 재연결은 백그라운드에서 실패한다
	for id, want := range map[string]string{gone: "재연결 실패", manual: "manual"} {
		task := mustTask(t, d, id)
		if task.State != "input-required" || task.Job.Phase != board.JobInterrupted || !strings.Contains(task.Job.LastError, want) || task.Job.Attempts != 1 {
			t.Fatalf("%s = %s/%s/%q", id, task.State, task.Job.Phase, task.Job.LastError)
		}
	}
}

func TestRecoverJobsSkipsLiveRunner(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	seedOrphan(t, d, board.ResumeSession, "sess-old", os.Getppid())
	if rep, _ := d.RecoverJobs(); len(rep.Resumed)+len(rep.Interrupted) != 0 {
		t.Fatalf("살아 있는 runner 의 작업을 넘겨받음: %+v", rep)
	}
}

func TestHoldLeaseRenewsCoordinatorBeforeExpiry(t *testing.T) {
	d := newTestDispatcher(t, nil)
	lease, err := d.Board.ClaimCoordinator("claude", 0, 2*time.Minute, "test", nil, false)
	if err != nil {
		t.Fatalf("리스 확보 실패: %v", err)
	}
	d.renewLeaseFor("claude")
	got, _ := d.Board.GetCoordinator()
	if got.LeaseUntil <= lease.LeaseUntil+60 {
		t.Fatalf("리스가 갱신되지 않음: %v → %v", lease.LeaseUntil, got.LeaseUntil)
	}
}

func TestRecoverJobsResumesVerifyWithoutNewTurn(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	id := seedOrphan(t, d, board.ResumeSession, "", deadPID(t))
	_, _ = d.Board.UpdateTaskJob(id, nil, func(task *board.Task) error {
		task.Job.Phase, task.Job.Verify, task.Job.Attempts, task.Job.MaxAttempts = board.JobVerifying, "true", 1, 1
		return nil
	})
	if rep, err := d.RecoverJobs(); err != nil || len(rep.Resumed) != 1 {
		t.Fatalf("RecoverJobs = %+v, %v", rep, err)
	}
	d.Wait()
	task := mustTask(t, d, id)
	if task.State != "completed" || !task.Job.Verified || task.Job.Attempts != 1 {
		t.Fatalf("검증 재개 = %s/%v/%d, 원하는 값 completed/true/1", task.State, task.Job.Verified, task.Job.Attempts)
	}
}

func TestACPJobAcceptsJSONNumberAttempts(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	r, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{
		"prompt": "고쳐", "verify": "exit 1", "max_attempts": json.Number("1"),
	})
	if err == nil {
		t.Fatal("검증 실패가 오류로 돌아오지 않음")
	}
	if task := mustTask(t, d, r.(AgyDelegateResult).TaskID); task.Job.Attempts != 1 || task.State != "failed" {
		t.Fatalf("시도 = %d/%s, 원하는 값 1/failed", task.Job.Attempts, task.State)
	}
	if _, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{"prompt": "x", "max_attempts": json.Number("99")}); err == nil {
		t.Fatal("범위 밖 max_attempts 를 받아들임")
	}
}

func TestACPJobEmptyReplyNeedsReview(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	r, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{"prompt": "답 " + acptest.EmptyPrompt})
	if err != nil {
		t.Fatalf("위임 실패: %v", err)
	}
	if task := mustTask(t, d, r.(AgyDelegateResult).TaskID); task.State != "input-required" || task.Job.Verified {
		t.Fatalf("빈 응답 상태 = %s/%v, 원하는 값 input-required/false", task.State, task.Job.Verified)
	}
}

func TestJobOwnershipBlocksOtherRunner(t *testing.T) {
	d := newTestDispatcher(t, nil)
	id := seedOrphan(t, d, board.ResumeSession, "sess-old", os.Getppid())
	if err := d.Board.FinishOwnedJob(id, runnerID, "agy", "claude", "x", "completed", "", nil); !errors.Is(err, board.ErrNotJobOwner) {
		t.Fatalf("다른 runner 의 작업을 닫음: %v", err)
	}
	_, _ = d.Board.UpsertTask("claude", "agy", "", "canceled", id, "")
	_, _ = d.Board.UpdateTaskJob(id, nil, func(task *board.Task) error { task.Job.Runner = runnerID; return nil })
	if _, err := d.beginJobAttempt(id, true); !errors.Is(err, board.ErrJobClosed) {
		t.Fatalf("취소된 작업을 되살림: %v", err)
	}
}

func TestNonACPAgentRejectsJobOptions(t *testing.T) {
	d := newTestDispatcher(t, nil)
	_, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{"agent_id": "codex", "prompt": "x", "verify": "true"})
	if err == nil || !strings.Contains(err.Error(), "ACP") {
		t.Fatalf("비 ACP 에이전트가 verify 를 받아들임: %v", err)
	}
}

// 검증부터 재개했다가 실패해도, 기록된 세션이 없으면 새 세션으로 턴을 돌리지 않는다
func TestVerifyResumeWithoutSessionDoesNotOpenNewSession(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	id := seedOrphan(t, d, board.ResumeSession, "", deadPID(t))
	_, _ = d.Board.UpdateTaskJob(id, nil, func(task *board.Task) error {
		task.Job.Phase, task.Job.Verify = board.JobVerifying, "exit 1"
		return nil
	})
	if rep, err := d.RecoverJobs(); err != nil || len(rep.Resumed) != 1 {
		t.Fatalf("RecoverJobs = %+v, %v", rep, err)
	}
	d.Wait()
	task := mustTask(t, d, id)
	if task.State != "input-required" || task.Job.Attempts != 1 || task.SessionRef != "" {
		t.Fatalf("결과 = %s/%d/%q, 원하는 값 input-required/1/빈 세션", task.State, task.Job.Attempts, task.SessionRef)
	}
}
