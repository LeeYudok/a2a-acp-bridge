package dispatch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/acp/acptest"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

func TestFinishedJobReleasesACPSession(t *testing.T) {
	for _, tc := range []struct {
		name, config, resume string
		wantWorkers          int
		wantCloseRPC         bool
	}{
		{name: "default preserves session for reload", resume: board.ResumeSession},
		{name: "manual resume closes ACP session", resume: board.ResumeManual, wantCloseRPC: true},
		{name: "opt out keeps worker", config: `{"close_session_on_done":false,"session_idle_ttl":"0"}`, resume: board.ResumeSession, wantWorkers: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := filepath.Join(t.TempDir(), "methods")
			acptest.LogMethods(t, log)
			if tc.config != "" {
				writeJobsOffContract(t, tc.config)
			}
			d := newTestDispatcher(t, newMockPool(t))
			task := delegateAgy(t, d, map[string]any{"prompt": writePrompt, "resume": tc.resume, "verify": "true"})
			if task.Job.Phase != board.JobDone || task.SessionRef == "" {
				t.Fatalf("finished job lost its session reference: %+v", task)
			}
			methods, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(d.Pool.Snapshots()); got != tc.wantWorkers {
				t.Errorf("workers = %d, want %d", got, tc.wantWorkers)
			}
			if got := strings.Contains(string(methods), "session/close\n"); got != tc.wantCloseRPC {
				t.Errorf("session/close = %v, want %v", got, tc.wantCloseRPC)
			}
			if tc.resume == board.ResumeSession && tc.wantWorkers == 0 {
				if err := d.Pool.Reconnect(d.DefaultCwd, task.SessionRef); err != nil {
					t.Fatal(err)
				}
				methods, err = os.ReadFile(log)
				if err != nil || !strings.Contains(string(methods), "session/load\n") {
					t.Fatalf("session was not reloaded: %s, %v", methods, err)
				}
			}
		})
	}
}

func TestJobsConfigIdleTTL(t *testing.T) {
	for _, tc := range []struct {
		config string
		want   time.Duration
	}{
		{`{}`, 30 * time.Minute},
		{`{"session_idle_ttl":"15s"}`, 15 * time.Second},
		{`{"session_idle_ttl":"0"}`, 0},
	} {
		writeJobsConfig(t, tc.config)
		cfg, err := loadJobsConfig()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := cfg.idleTTL(); got != tc.want || err != nil {
			t.Fatalf("TTL for %s = %s, %v, want %s", tc.config, got, err, tc.want)
		}
	}
	writeJobsOffContract(t, `{"session_idle_ttl":"-1s"}`)
	if _, err := loadJobsConfig(); err == nil {
		t.Fatal("jobs.json accepted a negative TTL")
	}
}

func TestCompletedACPJobLeavesWorkerForConfiguredIdleTTL(t *testing.T) {
	writeJobsOffContract(t, `{"close_session_on_done":false,"session_idle_ttl":"50ms"}`)
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "finish"})
	if task.Job.Phase != board.JobDone || task.SessionRef == "" {
		t.Fatalf("job did not finish with a session: %+v", task)
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(d.Pool.Snapshots()) != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(d.Pool.Snapshots()) != 0 {
		t.Fatal("jobs.json idle TTL did not evict the worker")
	}
}
