package notify

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCommandNotifierJSONStdinAndEnvironment(t *testing.T) {
	dir := t.TempDir()
	stdinPath := filepath.Join(dir, "stdin.json")
	envPath := filepath.Join(dir, "env")
	n, err := New(Config{
		Enabled: true,
		Backend: BackendCommand,
		Command: []string{"sh", "-c", `cat > "$1"; env > "$2"`, "notify", stdinPath, envPath},
	})
	if err != nil {
		t.Fatalf("command notifier 생성 실패: %v", err)
	}
	ev := Event{
		TaskID: "task-101", Agent: "codex", State: StateCompleted, Cwd: dir,
		Project: "dok3orchestrator", Summary: "완료", Duration: 65 * time.Second,
	}
	if err := n.Notify(context.Background(), ev); err != nil {
		t.Fatalf("Notify 실패: %v", err)
	}
	rawStdin, err := os.ReadFile(stdinPath)
	if err != nil {
		t.Fatal(err)
	}
	var got commandPayload
	if err := json.Unmarshal(rawStdin, &got); err != nil {
		t.Fatalf("stdin JSON 파싱 실패 (%q): %v", string(rawStdin), err)
	}
	if got.Message != FormatMessage(ev) || got.TaskID != ev.TaskID || got.Agent != ev.Agent ||
		got.State != ev.State || got.Cwd != ev.Cwd || got.Project != ev.Project ||
		got.Summary != ev.Summary || got.DurationSeconds != 65 {
		t.Errorf("stdin JSON = %+v, 원하는 이벤트 %+v", got, ev)
	}
	env, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"DOK3_NOTIFY_TASK_ID=task-101",
		"DOK3_NOTIFY_AGENT=codex",
		"DOK3_NOTIFY_STATE=completed",
		"DOK3_NOTIFY_PROJECT=dok3orchestrator",
		"DOK3_NOTIFY_DURATION_SECONDS=65",
	} {
		if !strings.Contains(string(env), want) {
			t.Errorf("환경변수에 %q 없음", want)
		}
	}
}

func TestCommandNotifierFailureAndCancel(t *testing.T) {
	t.Run("non-zero exit includes stderr", func(t *testing.T) {
		n, err := New(Config{
			Enabled: true,
			Backend: BackendCommand,
			Command: []string{"sh", "-c", "cat >/dev/null; echo command-failed >&2; exit 7"},
		})
		if err != nil {
			t.Fatal(err)
		}
		err = n.Notify(context.Background(), Event{State: StateFailed})
		if err == nil || !strings.Contains(err.Error(), "command-failed") {
			t.Fatalf("오류 = %v, 원하는 값 command-failed 포함", err)
		}
	})

	t.Run("context canceled stops command", func(t *testing.T) {
		n, err := New(Config{
			Enabled: true,
			Backend: BackendCommand,
			Command: []string{"sh", "-c", "sleep 5"},
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		err = n.Notify(ctx, Event{State: StateSuspended})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("오류 = %v, 원하는 값 context.DeadlineExceeded", err)
		}
	})
}
