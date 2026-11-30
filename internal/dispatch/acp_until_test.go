package dispatch

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/acp/acptest"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

func delegateAgy(t *testing.T, d *Dispatcher, args map[string]any) board.Task {
	t.Helper()
	r, err := d.CallTool(context.Background(), "acp_delegate_to_agy", args)
	if err != nil {
		t.Fatalf("위임 실패: %v", err)
	}
	d.Wait()
	return mustTask(t, d, r.(AgyDelegateResult).TaskID)
}

func TestUntilDoneContinuesWithoutMarker(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "끝까지 " + acptest.PartialOnce})
	last := task.Messages[len(task.Messages)-1].Content
	if task.State != "completed" || task.Job.Attempts != 2 || strings.Contains(last, doneMarker) {
		t.Fatalf("결과 = %s/%d, 응답 %q", task.State, task.Job.Attempts, last)
	}
}

func TestUntilDoneOffKeepsSingleTurn(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "한 번 " + acptest.PartialOnce, "until_done": false})
	if task.State != "completed" || task.Job.Attempts != 1 {
		t.Fatalf("결과 = %s/%d, 원하는 값 completed/1", task.State, task.Job.Attempts)
	}
}

func TestRuntimeErrorRetriesInSameSession(t *testing.T) {
	old := retryBackoff
	retryBackoff = func(int) time.Duration { return 0 }
	t.Cleanup(func() { retryBackoff = old })
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "죽었다 살아나기 " + acptest.CrashOnce})
	if task.State != "completed" || task.Job.Attempts != 2 || task.SessionRef != "sess-mock-1" {
		t.Fatalf("결과 = %s/%d/%s, 원하는 값 completed/2/sess-mock-1", task.State, task.Job.Attempts, task.SessionRef)
	}
}

func TestDeadlineSuspendsAndRecoveryResumes(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	d.AsyncTimeout = 300 * time.Millisecond
	task := delegateAgy(t, d, map[string]any{"prompt": "오래 " + acptest.HoldPrompt, "async": true})
	if task.State != "working" || task.Job.Phase != board.JobSuspended {
		t.Fatalf("시간 상한 뒤 = %s/%s, 원하는 값 working/suspended", task.State, task.Job.Phase)
	}
	if rep, _ := d.RecoverJobs(); len(rep.Resumed) != 0 {
		t.Fatalf("살아 있는 자기 작업을 다시 넘겨받음: %+v", rep)
	}
	_, _ = d.Board.UpdateTaskJob(task.TaskID, nil, func(t *board.Task) error {
		t.Job.Runner, t.Job.RunnerPID = "old-runner", 0 // 프로세스가 끝난 상황
		return nil
	})
	if rep, err := d.RecoverJobs(); err != nil || len(rep.Resumed) != 1 {
		t.Fatalf("RecoverJobs = %+v, %v", rep, err)
	}
	d.Wait()
	if got := mustTask(t, d, task.TaskID); got.Job.Attempts != 2 || got.Job.Phase != board.JobSuspended {
		t.Fatalf("재개 뒤 = %d/%s, 원하는 값 2/suspended", got.Job.Attempts, got.Job.Phase)
	}
}

func TestWatchJobsRecoversOrphans(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	id := seedOrphan(t, d, board.ResumeManual, "sess-old", deadPID(t))
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	d.WatchJobs(ctx, 20*time.Millisecond, nil)
	if task := mustTask(t, d, id); task.State != "input-required" {
		t.Fatalf("감시 뒤 상태 = %s, 원하는 값 input-required", task.State)
	}
}

func TestDoneMarkerParsing(t *testing.T) {
	for in, want := range map[string]bool{"끝\nDOK3_DONE": true, "끝\n`DOK3_DONE`\n": true, "DOK3_DONE 아님\n남음": false, "": false} {
		if hasDoneMarker(in) != want {
			t.Fatalf("hasDoneMarker(%q) != %v", in, want)
		}
	}
	if got := stripDoneMarker("결과\n**DOK3_DONE**"); got != "결과" {
		t.Fatalf("stripDoneMarker = %q", got)
	}
}
