package dispatch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/notify"
)

type recordingNotifier struct {
	mu     sync.Mutex
	events []notify.Event
	fail   func(attempt int) error
	calls  atomic.Int32
}

func (r *recordingNotifier) Notify(ctx context.Context, ev notify.Event) error {
	n := int(r.calls.Add(1))
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
	if r.fail != nil {
		return r.fail(n)
	}
	return nil
}

func (r *recordingNotifier) snapshot() []notify.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]notify.Event, len(r.events))
	copy(out, r.events)
	return out
}

func fastNotifyRetry(t *testing.T) {
	t.Helper()
	prev := notifyRetryDelay
	notifyRetryDelay = time.Millisecond
	t.Cleanup(func() { notifyRetryDelay = prev })
}

func TestJobsConfigNotifyValidation(t *testing.T) {
	for _, tc := range []struct {
		name, raw   string
		wantEnabled bool
	}{
		{"valid enabled", `{"notify":{"enabled":true,"states":["failed","input-required"]}}`, true},
		{"valid disabled", `{"notify":{"enabled":false}}`, false},
		{"valid discord", `{"notify":{"enabled":true,"backend":"discord","webhook_url_env":"DOK3_DISCORD_HOOK"}}`, true},
		{"valid command", `{"notify":{"enabled":true,"backend":"command","command":["/bin/echo"]}}`, true},
		{"invalid state", `{"notify":{"enabled":true,"states":["canceled"]}}`, false},
		{"unknown backend", `{"notify":{"enabled":true,"backend":"unknown"}}`, false},
		{"discord missing secret", `{"notify":{"enabled":true,"backend":"discord"}}`, false},
		{"invalid notify type", `{"notify":{"enabled":"true"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeJobsConfig(t, tc.raw)
			cfg, err := loadJobsConfig()
			if err != nil {
				t.Fatalf("loadJobsConfig() err = %v, want nil", err)
			}
			if cfg.Notify == nil || cfg.Notify.Enabled != tc.wantEnabled {
				t.Fatalf("cfg.Notify.Enabled = %v, want %v", cfg.Notify, tc.wantEnabled)
			}
		})
	}
}

func TestJobNotifyStateFilterAndFailureIsolation(t *testing.T) {
	fastNotifyRetry(t)

	t.Run("completed filtered out when only failed and input-required enabled", func(t *testing.T) {
		writeJobsOffContract(t, `{"notify":{"enabled":true,"states":["failed","input-required"]}}`)
		rec := &recordingNotifier{}
		d := newTestDispatcher(t, newMockPool(t))
		d.Notifier = rec

		task := delegateAgy(t, d, map[string]any{"prompt": "finish", "verify": "true"})
		d.Wait()
		if task.State != "completed" {
			t.Fatalf("state = %s, want completed", task.State)
		}
		if got := len(rec.snapshot()); got != 0 {
			t.Fatalf("알림 수 = %d, 원하는 값 0 (필터링되어야 함)", got)
		}
	})

	t.Run("failed verify sends failed notification", func(t *testing.T) {
		writeJobsOffContract(t, `{"notify":{"enabled":true,"states":["failed","input-required"]}}`)
		rec := &recordingNotifier{}
		d := newTestDispatcher(t, newMockPool(t))
		d.Notifier = rec

		_, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{
			"prompt": "fail check", "verify": "false", "max_attempts": 1, "mode": "read-only",
		})
		if err == nil {
			t.Fatal("검증 실패가 에러를 돌려줘야 함")
		}
		d.Wait()
		evs := rec.snapshot()
		if len(evs) != 1 {
			t.Fatalf("알림 수 = %d, 원하는 값 1", len(evs))
		}
		if evs[0].State != notify.StateFailed || evs[0].Agent != "agy" || evs[0].TaskID == "" || evs[0].Project == "" {
			t.Fatalf("이벤트 불일치: %+v", evs[0])
		}
	})

	t.Run("notify error retries once without blocking completion", func(t *testing.T) {
		writeJobsOffContract(t, `{"notify":{"enabled":true}}`)
		rec := &recordingNotifier{fail: func(int) error { return errors.New("ssh down") }}
		d := newTestDispatcher(t, newMockPool(t))
		d.Notifier = rec

		raw, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{
			"prompt": "finish despite notify failure", "verify": "true",
		})
		if err != nil {
			t.Fatalf("알림 실패가 작업을 막음: %v", err)
		}
		res := raw.(AgyDelegateResult)
		if res.BoardWarning != "" {
			t.Fatalf("알림 실패가 BoardWarning 에 남음: %q", res.BoardWarning)
		}
		d.Wait()
		task, err := d.Board.GetTask(res.TaskID)
		if err != nil || task.State != "completed" {
			t.Fatalf("태스크 상태 = %+v, err = %v, want completed", task, err)
		}
		if got := rec.calls.Load(); got != 2 {
			t.Fatalf("재시도 포함 호출 수 = %d, 원하는 값 2", got)
		}
	})

	t.Run("suspended and input-required transitions notify", func(t *testing.T) {
		writeJobsOffContract(t, `{"notify":{"enabled":true,"states":["suspended","input-required"]}}`)
		rec := &recordingNotifier{}
		d := newTestDispatcher(t, newMockPool(t))
		d.Notifier = rec

		msg, err := d.Board.SendMessage("claude", "agy", "work", "delegate", "")
		if err != nil {
			t.Fatal(err)
		}
		_, err = d.Board.UpdateTaskJob(msg.TaskID, &board.TaskJob{
			Agent: "agy", Prompt: "work", Cwd: d.DefaultCwd, Resume: board.ResumeSession,
			Phase: board.JobRunning, MaxAttempts: 3, Runner: runnerID, RunnerPID: os.Getpid(),
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		r := &jobRun{
			agentID: "agy",
			t:       agyTurn{taskID: msg.TaskID, cwd: d.DefaultCwd, sid: "sess-1"},
		}
		d.suspendJob(r, board.TaskJob{Resume: board.ResumeSession, MaxAttempts: 3}, jobTurn{}, "시간 상한", board.JobSuspended)
		d.Wait()
		d.interruptJob(msg.TaskID, "수동 확인 필요")
		d.Wait()

		evs := rec.snapshot()
		if len(evs) != 2 {
			t.Fatalf("알림 수 = %d, 원하는 값 2 (%+v)", len(evs), evs)
		}
		if evs[0].State != notify.StateSuspended || evs[1].State != notify.StateInputRequired {
			t.Fatalf("상태 순서 = [%s, %s], 원하는 값 [suspended, input-required]", evs[0].State, evs[1].State)
		}
	})
}

func TestJobNotifyQueueViaFakeSSH(t *testing.T) {
	fastNotifyRetry(t)
	dir := t.TempDir()
	logFile := filepath.Join(dir, "ssh.log")
	fakeSSH := filepath.Join(dir, "ssh")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$FAKE_SSH_LOG\"\n"
	if err := os.WriteFile(fakeSSH, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_SSH_LOG", logFile)

	writeJobsOffContract(t, `{"notify":{"enabled":true,"backend":"notify_queue","states":["completed"]}}`)
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "hello notify_queue", "verify": "true"})
	d.Wait()
	if task.State != "completed" {
		t.Fatalf("state = %s, want completed", task.State)
	}
	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("가짜 ssh 로그가 없음: %v", err)
	}
	out := string(raw)
	for _, want := range []string{"ConnectTimeout=8", "BatchMode=yes", "pig", "INSERT INTO notify_queue(message,source,channel) VALUES (:'m',:'src',:'ch')"} {
		if !strings.Contains(out, want) {
			t.Errorf("ssh 호출 인자에 %q 없음:\n%s", want, out)
		}
	}
}

func TestJobNotifyImmediateCloseCancelsDelivery(t *testing.T) {
	fastNotifyRetry(t)
	prevWait := notifyWaitTimeout
	prevResolve := notifyResolveProject
	notifyWaitTimeout = time.Millisecond
	t.Cleanup(func() {
		notifyWaitTimeout = prevWait
		notifyResolveProject = prevResolve
	})

	policy := &jobsConfig{Notify: &notify.Config{Enabled: true}}

	t.Run("immediate Close cancels pending notification before backend call", func(t *testing.T) {
		release := make(chan struct{})
		notifyResolveProject = func(ctx context.Context, cwd string) string {
			<-release
			return "dok3orchestrator"
		}
		rec := &recordingNotifier{}
		d := newTestDispatcher(t, nil)
		d.Notifier = rec
		defer func() {
			select {
			case <-release:
			default:
				close(release)
			}
			d.notifyWG.Wait()
		}()

		d.sendJobNotify(policy, notify.Event{
			TaskID: "task-close-1", Agent: "agy", State: notify.StateFailed, Cwd: d.DefaultCwd,
		})
		d.notifyMu.Lock()
		hasCtx := d.notifyCtx != nil && d.notifyCancel != nil
		d.notifyMu.Unlock()
		if !hasCtx {
			t.Fatal("sendJobNotify 반환 시점에 notifyCtx/notifyCancel 이 동기 초기화되지 않음")
		}

		d.Close()
		if !errors.Is(d.notifyContext().Err(), context.Canceled) {
			t.Fatalf("Close 후 notifyCtx.Err() = %v, want context.Canceled", d.notifyContext().Err())
		}
		close(release)
		d.notifyWG.Wait()

		if got := rec.calls.Load(); got != 0 {
			t.Fatalf("Close 후 백엔드 알림이 호출됨: calls=%d, want 0", got)
		}
	})

	t.Run("Close before sendJobNotify prevents delivery", func(t *testing.T) {
		notifyResolveProject = notify.ResolveProject
		rec := &recordingNotifier{}
		d := newTestDispatcher(t, nil)
		d.Notifier = rec

		d.Close()
		d.sendJobNotify(policy, notify.Event{
			TaskID: "task-close-2", Agent: "agy", State: notify.StateFailed, Project: "dok3orchestrator",
		})
		d.notifyWG.Wait()

		if got := rec.calls.Load(); got != 0 {
			t.Fatalf("Close 이후 sendJobNotify 가 백엔드를 호출함: calls=%d, want 0", got)
		}
	})
}
