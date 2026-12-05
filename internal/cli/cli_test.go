package cli

import (
	"context"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/acp"
	"github.com/LeeYudok/dok3orchestrator/internal/acp/acptest"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

func TestMain(m *testing.M) {
	_ = os.Setenv("A2A_JOBS_FILE", "/nonexistent/dok3orchestrator-test/jobs.json") // 개발 머신 jobs.json 격리(#71 교훈)
	_ = os.Unsetenv("A2A_AGENT_CREDENTIALS_FILE")
	_ = os.Unsetenv("A2A_AGENT_TOKEN")
	acptest.Main(m)
}

func TestWithCommandTimeout(t *testing.T) {
	longCtx, cancel, err := withCommandTimeout(context.Background(), 5*time.Minute)
	if err != nil {
		t.Fatalf("5분 타임아웃 생성 실패: %v", err)
	}
	defer cancel()
	if dl, ok := longCtx.Deadline(); !ok || time.Until(dl) <= 4*time.Minute {
		t.Fatalf("5분 타임아웃 데드라인 미적용: ok=%v, dl=%v", ok, dl)
	}
	if _, _, err := withCommandTimeout(context.Background(), 0); err == nil {
		t.Fatal("0 타임아웃은 오류를 반환해야 합니다")
	}
}

func TestCLIFlagsTimeoutAndCwd(t *testing.T) {
	config := filepath.Join(t.TempDir(), "jobs.json")
	if err := os.WriteFile(config, []byte(`{"close_session_on_done":false,"prompt_contract":"off"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_JOBS_FILE", config)
	pool := acp.NewSessionPool(acptest.Command(t))
	t.Cleanup(pool.CloseAll)
	customDir := t.TempDir()
	d := &dispatch.Dispatcher{Board: board.New(filepath.Join(t.TempDir(), "board.json")), Pool: pool, DefaultCwd: t.TempDir()}
	ctx := context.Background()

	if err := runAskAgyCmd(ctx, d, d.DefaultCwd, []string{
		"-s", "cli-check", "-cwd", customDir, "-timeout", "5m", "-mode", "plan", "CLI 테스트",
	}); err != nil {
		t.Fatalf("runAskAgyCmd 실패: %v", err)
	}
	snaps := pool.Snapshots()
	if len(snaps) != 1 || snaps[0].Cwd != customDir || snaps[0].Mode != "plan" {
		t.Fatalf("워커 스냅샷 불일치: %+v (원하는 cwd=%s)", snaps, customDir)
	}
	if err := runAskAgyCmd(ctx, d, d.DefaultCwd, []string{"-timeout", "0s", "실패"}); err == nil {
		t.Fatal("ask-agy 0s 타임아웃은 실패해야 합니다")
	}
	if err := runAskCodexCmd(ctx, d, d.DefaultCwd, []string{"-timeout", "-1s", "실패"}); err == nil {
		t.Fatal("ask-codex 음수 타임아웃은 실패해야 합니다")
	}
	if err := runSessionCtrlCmd(ctx, d, d.DefaultCwd, "set-mode", []string{
		"-s", "cli-check", "-cwd", customDir, "-timeout", "2m", "-mode", "auto",
	}); err != nil {
		t.Fatalf("runSessionCtrlCmd 실패: %v", err)
	}
	acptest.ListOnly(t)
	if err := runAgySessionsCmd(ctx, pool, d.DefaultCwd, []string{
		"-cwd", customDir, "-timeout", "2m", "-cursor", "previous-page",
	}); err != nil {
		t.Fatalf("runAgySessionsCmd 실패: %v", err)
	}
}

func TestInboxPeekAndCoordCLI(t *testing.T) {
	agentsFile := filepath.Join(t.TempDir(), "agents.json")
	if err := os.WriteFile(agentsFile, []byte(`[
		{"id":"agy","coordinator_capable":true,"executor":{"type":"acp","command":["agy","acp"]}},
		{"id":"hermes","coordinator_capable":true,"executor":{"type":"acp","command":["hermes","acp"]}}
	]`), 0o600); err != nil {
		t.Fatalf("agents.json 쓰기 실패: %v", err)
	}
	t.Setenv("A2A_AGENTS_FILE", agentsFile)
	t.Setenv("A2A_JOBS_FILE", filepath.Join(t.TempDir(), "jobs.json"))

	b := board.New(filepath.Join(t.TempDir(), "board.json"))
	d := &dispatch.Dispatcher{Board: b, Caller: "agy", DefaultCwd: t.TempDir()}
	ctx := context.Background()

	if _, err := b.SendMessage("agy", "codex", "읽기 전용 테스트", "sync", ""); err != nil {
		t.Fatalf("SendMessage 실패: %v", err)
	}
	if err := runInboxCmd(ctx, d, []string{"-peek", "codex"}); err != nil {
		t.Fatalf("inbox -peek 실패: %v", err)
	}
	unread, err := b.ReceiveMessages("codex", true, false, 10)
	if err != nil || len(unread) != 1 {
		t.Fatalf("inbox -peek 후에도 미읽음 1건이 남아야 합니다: len=%d, err=%v", len(unread), err)
	}

	// 승계 승인 없이 비지휘자 claim 은 거절돼야 함(#105)
	if err := runCoordCmd(ctx, d, []string{"claim", "-agent", "agy", "-expected-term", "0", "-ttl", "30m", "-reason", "초기"}); err == nil {
		t.Fatal("승인 없는 coord claim 은 실패해야 합니다")
	}
	// --by user 없는 assign 거절
	if err := runCoordCmd(ctx, d, []string{"assign", "-to", "agy", "-reason", "지휘자는 너야"}); err == nil {
		t.Fatal("--by user 없는 coord assign 은 실패해야 합니다")
	}
	// 운영자 CLI coord assign --by user 성공
	if err := runCoordCmd(ctx, d, []string{"assign", "-by", "user", "-to", "agy", "-ttl", "30m", "-reason", "지휘자는 너야"}); err != nil {
		t.Fatalf("coord assign 실패: %v", err)
	}
	// 에이전트(PoolActor=codex)가 --by user 를 붙여도 assign 거절
	agentD := &dispatch.Dispatcher{Board: b, Caller: "codex", PoolActor: "codex", DefaultCwd: d.DefaultCwd}
	if err := runCoordCmd(ctx, agentD, []string{"assign", "-by", "user", "-to", "codex", "-reason", "사칭"}); err == nil {
		t.Fatal("에이전트 PoolActor 로 coord assign --by user 는 실패해야 합니다")
	}
	if err := runCoordCmd(ctx, d, []string{"deputy", "-by", "user", "-to", "codex", "-reason", "부지휘자"}); err != nil {
		t.Fatalf("coord deputy 실패: %v", err)
	}
	if err := runCoordCmd(ctx, d, []string{"succession", "-by", "user", "-agents", "codex,claude"}); err != nil {
		t.Fatalf("coord succession 실패: %v", err)
	}
	if err := runCoordCmd(ctx, d, []string{"renew", "-agent", "agy", "-expected-term", "1", "-ttl", "45m"}); err != nil {
		t.Fatalf("coord renew 실패: %v", err)
	}
	if err := runCoordCmd(ctx, d, []string{"handoff", "-agent", "agy", "-to", "hermes", "-expected-term", "1", "-reason", "이양"}); err != nil {
		t.Fatalf("coord handoff 실패: %v", err)
	}
	cur, err := b.GetCoordinator()
	if err != nil || cur == nil || cur.Leader != "hermes" || cur.Term != 2 || cur.AssignedBy != "handoff" {
		t.Fatalf("coord handoff 결과 불일치: cur=%+v, err=%v", cur, err)
	}
}

func TestServeRejectsTooShortRecoverInterval(t *testing.T) {
	for _, v := range []string{"0s", "-5s", "500ms"} {
		if err := runServeCmd(nil, []string{"-addr", "127.0.0.1:0", "-recover-interval", v}); err == nil || !strings.Contains(err.Error(), "recover-interval") {
			t.Fatalf("-recover-interval %s 를 받아들임: %v", v, err)
		}
	}
}

func TestJobFlagsOnlyPassExplicitAttempts(t *testing.T) {
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	j := addJobFlags(fs)
	_ = fs.Parse([]string{})
	if _, ok := j.apply(fs, map[string]any{})["max_attempts"]; ok {
		t.Fatal("-max-attempts 를 안 줬는데 max_attempts 를 넣음(jobs.json 값을 덮는다)")
	}
	fs2 := flag.NewFlagSet("y", flag.ContinueOnError)
	j2 := addJobFlags(fs2)
	_ = fs2.Parse([]string{"-max-attempts", "5"})
	if v := j2.apply(fs2, map[string]any{})["max_attempts"]; v != float64(5) {
		t.Fatalf("max_attempts = %v, 원하는 값 5", v)
	}
}

func TestStatusMineCLI(t *testing.T) {
	b := board.New(filepath.Join(t.TempDir(), "board.json"))
	if _, err := b.UpsertTask("claude", "codex", "my task", "working", "", ""); err != nil {
		t.Fatal(err)
	}
	d := &dispatch.Dispatcher{Board: b, Caller: "claude", DefaultCwd: t.TempDir()}
	if err := runSessionCtrlCmd(context.Background(), d, d.DefaultCwd, "status", []string{"-mine"}); err != nil {
		t.Fatalf("status -mine failed: %v", err)
	}
	if err := runSessionCtrlCmd(context.Background(), d, d.DefaultCwd, "status", []string{"--mine", "-state", "working"}); err != nil {
		t.Fatalf("status --mine -state working failed: %v", err)
	}
}
