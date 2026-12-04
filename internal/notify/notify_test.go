package notify

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestConfigValidateAndStateFilter(t *testing.T) {
	t.Run("default allows all four states", func(t *testing.T) {
		cfg := Config{Enabled: true}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("유효한 기본 설정 거부: %v", err)
		}
		for _, st := range []string{StateCompleted, StateFailed, StateInputRequired, StateSuspended, StateCoordinator} {
			if !cfg.AllowsState(st) {
				t.Errorf("상태 %q 허용 = false, 원하는 값 true", st)
			}
		}
		for _, st := range []string{"canceled", "working", "submitted", ""} {
			if cfg.AllowsState(st) {
				t.Errorf("비대상 상태 %q 허용 = true, 원하는 값 false", st)
			}
		}
	})

	t.Run("explicit states filter", func(t *testing.T) {
		cfg := Config{Enabled: true, States: []string{StateFailed, StateInputRequired}}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("필터 설정 거부: %v", err)
		}
		if cfg.AllowsState(StateCompleted) || cfg.AllowsState(StateSuspended) {
			t.Fatal("필터 외 상태가 허용됨")
		}
		if !cfg.AllowsState(StateFailed) || !cfg.AllowsState(StateInputRequired) {
			t.Fatal("필터 내 상태가 거부됨")
		}
	})

	t.Run("invalid values rejected", func(t *testing.T) {
		cases := []struct {
			name string
			cfg  Config
		}{
			{"invalid state", Config{Enabled: true, States: []string{"unknown"}}},
			{"unknown backend", Config{Enabled: true, Backend: "telegram"}},
			{"option-like host", Config{Enabled: true, Host: "-oProxyCommand=id"}},
			{"shell metachar host", Config{Enabled: true, Host: "pig;id"}},
			{"shell metachar source", Config{Enabled: true, Source: "a'b"}},
			{"shell metachar db", Config{Enabled: true, DB: "db;drop"}},
		}
		for _, tc := range cases {
			if err := tc.cfg.Validate(); err == nil {
				t.Errorf("%s: 오류가 나와야 하는데 nil", tc.name)
			}
		}
	})

	t.Run("disabled returns nil notifier", func(t *testing.T) {
		n, err := New(Config{Enabled: false})
		if err != nil || n != nil {
			t.Fatalf("New(disabled) = (%v, %v), 원하는 값 (nil, nil)", n, err)
		}
	})
}

func TestBackendRegistration(t *testing.T) {
	const customName = "test_custom_backend"
	var called atomic.Int32
	Register(customName, func(cfg Config) (Notifier, error) {
		return funcNotifier(func(ctx context.Context, ev Event) error {
			called.Add(1)
			return nil
		}), nil
	})
	n, err := New(Config{Enabled: true, Backend: customName})
	if err != nil || n == nil {
		t.Fatalf("등록한 백엔드 생성 실패: %v", err)
	}
	if err := n.Notify(context.Background(), Event{TaskID: "task-1", State: StateCompleted}); err != nil {
		t.Fatalf("알림 전송 실패: %v", err)
	}
	if got := called.Load(); got != 1 {
		t.Fatalf("호출 횟수 = %d, 원하는 값 1", got)
	}
}

func TestDeliverRetriesOnce(t *testing.T) {
	var attempts atomic.Int32
	n := funcNotifier(func(ctx context.Context, ev Event) error {
		if attempts.Add(1) == 1 {
			return errors.New("일시 오류")
		}
		return nil
	})
	if err := Deliver(context.Background(), n, Event{TaskID: "t1", State: StateFailed}, time.Millisecond, time.Second); err != nil {
		t.Fatalf("재시도 성공해야 하는데 오류: %v", err)
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("시도 횟수 = %d, 원하는 값 2", got)
	}

	var failAttempts atomic.Int32
	alwaysFail := funcNotifier(func(ctx context.Context, ev Event) error {
		failAttempts.Add(1)
		return errors.New("계속 실패")
	})
	if err := Deliver(context.Background(), alwaysFail, Event{TaskID: "t2", State: StateFailed}, time.Millisecond, time.Second); err == nil {
		t.Fatal("2회 모두 실패했는데 nil 반환")
	}
	if got := failAttempts.Load(); got != 2 {
		t.Fatalf("실패 시 시도 횟수 = %d, 원하는 값 2", got)
	}

	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	var canceledAttempts atomic.Int32
	onCanceled := funcNotifier(func(ctx context.Context, ev Event) error {
		canceledAttempts.Add(1)
		return nil
	})
	if err := Deliver(cctx, onCanceled, Event{TaskID: "t3", State: StateFailed}, time.Millisecond, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("취소된 컨텍스트 오류 = %v, 원하는 값 context.Canceled", err)
	}
	if got := canceledAttempts.Load(); got != 0 {
		t.Fatalf("취소된 컨텍스트에서 백엔드 호출됨: calls=%d, want 0", got)
	}
}

func TestResolveProjectFromWorktree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 없음")
	}
	base := t.TempDir()
	repo := filepath.Join(base, "my-project")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "init", "-q")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "config", "user.name", "test")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "README.md")
	runGit(t, repo, "commit", "-q", "-m", "init")

	wt := filepath.Join(base, "worktree-task-999")
	runGit(t, repo, "worktree", "add", "-q", "-b", "wt-branch", wt)

	if got := ResolveProject(context.Background(), wt); got != "my-project" {
		t.Fatalf("worktree 프로젝트명 = %q, 원하는 값 %q", got, "my-project")
	}

	nonGit := filepath.Join(base, "plain-dir")
	if err := os.MkdirAll(nonGit, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := ResolveProject(context.Background(), nonGit); got != "plain-dir" {
		t.Fatalf("비 git 폴더 프로젝트명 = %q, 원하는 값 %q", got, "plain-dir")
	}
}

type funcNotifier func(ctx context.Context, ev Event) error

func (f funcNotifier) Notify(ctx context.Context, ev Event) error { return f(ctx, ev) }

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v 실패: %v: %s", args, err, out)
	}
}
