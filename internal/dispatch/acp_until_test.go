package dispatch

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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
	logPath := filepath.Join(t.TempDir(), "methods.log")
	acptest.LogMethods(t, logPath)
	old := retryBackoff
	retryBackoff = func(int) time.Duration { return 0 }
	t.Cleanup(func() { retryBackoff = old })
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "죽었다 살아나기 " + acptest.CrashOnce})
	if task.State != "completed" || task.Job.Attempts != 2 || task.SessionRef != "sess-mock-1" {
		t.Fatalf("결과 = %s/%d/%s, 원하는 값 completed/2/sess-mock-1", task.State, task.Job.Attempts, task.SessionRef)
	}
	raw, _ := os.ReadFile(logPath)
	if n := strings.Count(string(raw), "session/new"); n != 1 || !strings.Contains(string(raw), "session/load") {
		t.Fatalf("재시도가 같은 세션에 붙지 않음: session/new %d회\n%s", n, raw)
	}
}

func TestVerifyWaitsForDoneMarker(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "검증 " + acptest.PartialOnce, "verify": "true"})
	if task.State != "completed" || task.Job.Attempts != 2 || !task.Job.Verified {
		t.Fatalf("결과 = %s/%d/%v, 원하는 값 completed/2/true", task.State, task.Job.Attempts, task.Job.Verified)
	}
}

func TestVerifyDeadlineKeepsVerifyingPhase(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	// 턴은 끝나고 검증(sleep 5) 중에 상한이 와야 한다. 모의 ACP 기동은 race 빌드에서 수백 ms~1s 가
	// 걸리고, 상한이 그 전에 걸리면 세션 기록 전이라 보류 대신 interrupted 가 된다. 기동을 넉넉히 덮는다.
	d.AsyncTimeout = 3 * time.Second
	task := delegateAgy(t, d, map[string]any{"prompt": "검증 오래", "verify": "sleep 5", "max_attempts": float64(2), "async": true})
	if task.State != "working" || task.Job.Phase != board.JobVerifying || task.Job.Runner != "" || task.Job.Attempts != 1 {
		t.Fatalf("검증 중 시간 상한 = %s/%s/%q/%d, 원하는 값 working/verifying/빈 runner/1", task.State, task.Job.Phase, task.Job.Runner, task.Job.Attempts)
	}
	// 복구는 턴 없이 검증부터 다시 하고, 검증 횟수가 상한에 닿으면 무한히 돌지 않고 사람 확인으로 넘긴다
	if rep, _ := d.RecoverJobs(); len(rep.Resumed) != 1 {
		t.Fatalf("검증 재개 실패: %+v", rep)
	}
	d.Wait()
	got := mustTask(t, d, task.TaskID)
	if got.State != "input-required" || got.Job.VerifyRuns != 2 || got.Job.Attempts != 1 {
		t.Fatalf("검증 상한 = %s/%d/%d, 원하는 값 input-required/2/1", got.State, got.Job.VerifyRuns, got.Job.Attempts)
	}
	if rep, _ := d.RecoverJobs(); len(rep.Resumed)+len(rep.Interrupted) != 0 {
		t.Fatalf("끝난 작업을 다시 넘겨받음: %+v", rep)
	}
}

func TestDeadlineWithManualResumeNeedsReview(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	// 기동 중에 상한이 걸려도 기대값(interrupted)이 같아 경쟁이 드러나지 않는다. 재개 정책 manual 로
	// 보류되는 경로를 실제로 타도록 기동 시간을 덮는 상한을 준다(PR #142 코드 리뷰 지적 3).
	d.AsyncTimeout = 3 * time.Second
	task := delegateAgy(t, d, map[string]any{"prompt": "오래 " + acptest.HoldPrompt, "resume": "manual", "async": true})
	if task.State != "input-required" || task.Job.Phase != board.JobInterrupted {
		t.Fatalf("manual 보류 = %s/%s, 원하는 값 input-required/interrupted", task.State, task.Job.Phase)
	}
}

func TestDeadlineSuspendsAndRecoveryResumes(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	// 시간 상한은 세션이 기록된 뒤에 와야 보류(suspended)로 갈 수 있다. 모의 ACP 프로세스 기동은
	// race 빌드에서 수백 ms~1s 가 걸리므로 짧은 상한은 기동과 경쟁해 간헐적으로 interrupted 가 됐다.
	d.AsyncTimeout = 3 * time.Second
	task := delegateAgy(t, d, map[string]any{"prompt": "오래 " + acptest.HoldPrompt, "async": true})
	if task.State != "working" || task.Job.Phase != board.JobSuspended {
		t.Fatalf("시간 상한 뒤 = %s/%s, 원하는 값 working/suspended", task.State, task.Job.Phase)
	}
	if task.Job.Runner != "" {
		t.Fatalf("보류한 작업의 실행 주체가 남음: %q", task.Job.Runner)
	}
	// 같은 상주 프로세스의 감시도 보류 작업을 넘겨받아 잇는다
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
	if got := stripDoneMarkers([]string{"중간", "13\nDOK3_DONE", "DOK3_DONE", "\n`DOK3_DONE`\n"}); !slices.Equal(got, []string{"중간", "13"}) {
		t.Fatalf("stripDoneMarkers = %q, 원하는 값 [중간 13]", got)
	}
}

func TestCodexAllMessagesDoneMarkerHandling(t *testing.T) {
	cases := []struct {
		name      string
		untilDone any
		messages  []string
		wantResp  string
		wantMsgs  []string
	}{
		{
			name:     "until_done 기본값에서 완료 표시 제거",
			messages: []string{"13\nDOK3_DONE"},
			wantResp: "13",
			wantMsgs: []string{"13"},
		},
		{
			name:      "until_done 에서 표시만 있는 메시지 제외",
			untilDone: true,
			messages:  []string{"중간 확인", "DOK3_DONE", "13\n**DOK3_DONE**"},
			wantResp:  "13",
			wantMsgs:  []string{"중간 확인", "13"},
		},
		{
			name:      "until_done 마지막 표시 전용 메시지 제외",
			untilDone: true,
			messages:  []string{"13", "`DOK3_DONE`"},
			wantResp:  "",
			wantMsgs:  []string{"13"},
		},
		{
			name:      "until_done=false 면 all_messages 그대로 유지",
			untilDone: false,
			messages:  []string{"중간 확인", "13\nDOK3_DONE", "DOK3_DONE"},
			wantResp:  "DOK3_DONE",
			wantMsgs:  []string{"중간 확인", "13\nDOK3_DONE", "DOK3_DONE"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			var lines []string
			lines = append(lines, `{"type":"thread.started","thread_id":"th-done-marker"}`)
			for _, msg := range tc.messages {
				raw, err := json.Marshal(map[string]any{
					"type": "item.completed",
					"item": map[string]any{"type": "agent_message", "text": msg},
				})
				if err != nil {
					t.Fatal(err)
				}
				lines = append(lines, string(raw))
			}
			script := filepath.Join(dir, "fake-codex")
			if err := os.WriteFile(script+".jsonl", []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(script, []byte("#!/bin/sh\ncat \"$0.jsonl\"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("A2A_AGENTS_FILE", filepath.Join(dir, "agents.json"))
			t.Setenv("A2A_POOL_FILE", filepath.Join(dir, "pool.json"))
			t.Setenv("A2A_CODEX_COMMAND", script)
			t.Setenv("A2A_CODEX_AGENT_ID", "")

			d := newTestDispatcher(t, nil)
			args := map[string]any{"prompt": "5 더하기 8"}
			if tc.untilDone != nil {
				args["until_done"] = tc.untilDone
			}
			res, err := d.callDelegateCodex(context.Background(), args)
			if err != nil {
				t.Fatalf("Codex 위임 실패: %v", err)
			}
			if res.Response != tc.wantResp {
				t.Fatalf("response = %q, 원하는 값 %q", res.Response, tc.wantResp)
			}
			if !slices.Equal(res.AllMessages, tc.wantMsgs) {
				t.Fatalf("all_messages = %q, 원하는 값 %q", res.AllMessages, tc.wantMsgs)
			}
		})
	}
}
