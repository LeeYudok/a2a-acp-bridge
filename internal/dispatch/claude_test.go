package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

func TestClaudeDelegationRecordsCallerAndSession(t *testing.T) {
	script := filepath.Join(t.TempDir(), "fake-claude")
	body := "#!/bin/sh\ncat >/dev/null\n" +
		`printf '{"type":"result","subtype":"success","is_error":false,"result":"클로드 응답","session_id":"sess-c1"}'` + "\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_CLAUDE_COMMAND", script)
	d := newTestDispatcher(t, nil)
	ctx := context.Background()

	raw, err := d.CallTool(ctx, "a2a_delegate_to_claude", map[string]any{"prompt": "리뷰해 줘", "from_agent": "agy", "session_name": "review"})
	if err != nil {
		t.Fatalf("Claude 위임 실패: %v", err)
	}
	res := raw.(ClaudeDelegateResult)
	if res.Response != "클로드 응답" || res.SessionID != "sess-c1" || res.PermissionMode != "plan" {
		t.Fatalf("결과 = %+v", res)
	}
	if from, _ := lastMessagePair(t, d, "claude"); from != "agy" {
		t.Fatalf("위임 발신자 = %q, 원하는 값 agy", from)
	}
	if from, _ := lastMessagePair(t, d, "agy"); from != "claude" {
		t.Fatalf("응답 발신자 = %q, 원하는 값 claude", from)
	}
	if rec, err := d.Board.ResolveSession("review", "claude"); err != nil || rec.SessionID != "sess-c1" {
		t.Fatalf("명명 세션 저장 실패: %+v %v", rec, err)
	}
	if _, err := d.CallTool(ctx, "a2a_delegate_to_claude", map[string]any{"prompt": "x", "permission_mode": "bypassPermissions"}); err == nil {
		t.Fatal("허용하지 않은 permission_mode 는 거부해야 함")
	}
}

func writeFakeClaude(t *testing.T, body string) {
	t.Helper()
	script := filepath.Join(t.TempDir(), "fake-claude")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncat >/dev/null\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_CLAUDE_COMMAND", script)
}

// 명명 세션을 cwd 없이 이어가면 그 세션을 만든 디렉터리에서 실행해야 한다(PR #14 Codex 리뷰 P2)
func TestClaudeNamedSessionReusesStoredCwd(t *testing.T) {
	writeFakeClaude(t, `printf '{"type":"result","is_error":false,"result":"%s","session_id":"sess-cwd"}' "$PWD"`+"\n")
	d := newTestDispatcher(t, nil)
	repo, _ := filepath.EvalSymlinks(t.TempDir())
	ctx := context.Background()
	if _, err := d.CallTool(ctx, "a2a_delegate_to_claude", map[string]any{"prompt": "1", "session_name": "rev", "cwd": repo}); err != nil {
		t.Fatal(err)
	}
	raw, err := d.CallTool(ctx, "a2a_delegate_to_claude", map[string]any{"prompt": "2", "session_name": "rev"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := filepath.EvalSymlinks(raw.(ClaudeDelegateResult).Response); got != repo {
		t.Fatalf("두 번째 호출 cwd = %q, 원하는 값(저장된 세션 cwd) %q", got, repo)
	}
}

func TestClaudeFirstTurnUsesPreassignedSessionID(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "claude-args.log")
	writeFakeClaude(t, `sid=""
prev=""
for a in "$@"; do
  if [ "$prev" = "--session-id" ]; then sid="$a"; break; fi
  prev="$a"
done
printf '%s\n' "$*" > "`+logFile+`"
printf '{"type":"result","is_error":false,"result":"ok","session_id":"%s"}' "$sid"
`+"\n")
	d := newTestDispatcher(t, nil)
	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_claude", map[string]any{
		"prompt": "첫 턴", "until_done": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	res := raw.(ClaudeDelegateResult)
	task := mustTask(t, d, res.TaskID)
	if res.SessionID == "" || task.SessionRef != res.SessionID {
		t.Fatalf("session_id = %q, task.SessionRef = %q", res.SessionID, task.SessionRef)
	}
	args, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), "--session-id "+res.SessionID) || strings.Contains(string(args), "--resume") {
		t.Fatalf("첫 턴 인자 = %q, 원하는 값 --session-id %s", args, res.SessionID)
	}
}

func TestClaudeRecoveryResumesPreassignedSession(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "claude-recover.log")
	writeFakeClaude(t, `sid=""
prev=""
for a in "$@"; do
  if [ "$prev" = "--resume" ]; then sid="$a"; break; fi
  prev="$a"
done
printf '%s\n' "$*" > "`+logFile+`"
if [ -z "$sid" ]; then exit 2; fi
printf '{"type":"result","is_error":false,"result":"recovered","session_id":"%s"}' "$sid"
`+"\n")
	d := newTestDispatcher(t, nil)
	const sid = "123e4567-e89b-42d3-a456-426614174000"
	msg, err := d.Board.StartDelegation("user", "claude", "원래 요청", sid, nil)
	if err != nil {
		t.Fatal(err)
	}
	spec := board.TaskJob{
		Agent: "claude", Prompt: "원래 요청", Cwd: d.DefaultCwd, Resume: board.ResumeSession, Phase: board.JobRunning,
		Attempts: 1, MaxAttempts: 3, Runner: "old-runner", RunnerPID: deadPID(t), PermissionMode: "plan", SkipEvidence: true,
	}
	if _, err := d.Board.UpdateTaskJob(msg.TaskID, &spec, nil); err != nil {
		t.Fatal(err)
	}
	rep, err := d.RecoverJobs()
	if err != nil || len(rep.Resumed) != 1 || rep.Resumed[0] != msg.TaskID {
		t.Fatalf("RecoverJobs = %+v, %v", rep, err)
	}
	d.Wait()
	task := mustTask(t, d, msg.TaskID)
	if task.State != "completed" || task.SessionRef != sid {
		t.Fatalf("복구 결과 = %s/%q, 원하는 값 completed/%q", task.State, task.SessionRef, sid)
	}
	args, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), "--resume "+sid) || strings.Contains(string(args), "--session-id") {
		t.Fatalf("복구 인자 = %q, 원하는 값 --resume %s", args, sid)
	}
}

func TestClaudeStallBeforeFirstTurnKeepsSessionForRecovery(t *testing.T) {
	writeFakeClaude(t, "sleep 5\n")
	d := newTestDispatcher(t, nil)
	d.AsyncTimeout = 300 * time.Millisecond
	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_claude", map[string]any{"prompt": "느린 일", "async": true})
	if err != nil {
		t.Fatal(err)
	}
	res := raw.(ClaudeDelegateResult)
	if res.SessionID == "" {
		t.Fatal("첫 턴 응답에 세션 ID 가 없음")
	}
	d.Wait()
	task := mustTask(t, d, res.TaskID)
	if task.SessionRef != res.SessionID {
		t.Fatalf("첫 턴 전 세션 ID 기록 = %q, 원하는 값 %q", task.SessionRef, res.SessionID)
	}
}

// async 작업도 AsyncTimeout 을 지켜야 한다(PR #14 Codex 리뷰 P2)
func TestAsyncDelegationHonorsTimeout(t *testing.T) {
	writeFakeClaude(t, "sleep 5\n")
	d := newTestDispatcher(t, nil)
	d.AsyncTimeout = 300 * time.Millisecond
	start := time.Now()
	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_claude", map[string]any{"prompt": "느린 일", "async": true})
	if err != nil {
		t.Fatal(err)
	}
	d.Wait()
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("async 작업이 타임아웃을 무시함: %s", elapsed)
	}
	task, err := d.Board.GetTask(raw.(ClaudeDelegateResult).TaskID)
	// 시간 상한은 실패가 아니라 보류다(#67). 첫 턴 전에 세션 ID 를 미리 정해 두므로(#99)
	// 이어 갈 세션이 있어 사람 확인이 아니라 복구가 이어 갈 보류(working/suspended)로 둔다.
	if err != nil || task.State != "working" || task.Job.Phase != board.JobSuspended {
		t.Fatalf("타임아웃된 태스크 상태 = %q/%q (%v), 원하는 값 working/suspended", task.State, task.Job.Phase, err)
	}
	if task.SessionRef == "" {
		t.Fatal("첫 턴 전에 정한 세션 ID 가 기록되지 않음(#99)")
	}
}

// 첫 턴이 오류로 끝나도 미리 만든 세션 ID 를 재시도에서는 --resume 으로 이어야 한다(#99 회귀 방지).
func TestClaudeFirstTurnErrorResumesSessionOnRetry(t *testing.T) {
	dir := t.TempDir()
	countFile := filepath.Join(dir, "count")
	logFile := filepath.Join(dir, "args.log")
	writeFakeClaude(t, `printf '%s\n' "$*" >> "`+logFile+`"
if [ ! -f "`+countFile+`" ]; then
  : > "`+countFile+`"
  echo "transient error" >&2
  exit 1
fi
sid=""
prev=""
for a in "$@"; do
  if [ "$prev" = "--resume" ]; then sid="$a"; break; fi
  prev="$a"
done
if [ -z "$sid" ]; then echo "expected --resume" >&2; exit 2; fi
printf '{"type":"result","is_error":false,"result":"retried\\nDOK3_DONE","session_id":"%s"}' "$sid"
`+"\n")
	writeJobsOffContract(t, `{"require_evidence":false,"max_attempts":3}`)
	d := newTestDispatcher(t, nil)
	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_claude", map[string]any{
		"prompt": "첫 턴 오류 재시도", "max_attempts": 3,
	})
	if err != nil {
		t.Fatalf("Claude 재시도 위임 실패: %v", err)
	}
	res := raw.(ClaudeDelegateResult)
	argsBytes, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(argsBytes)), "\n")
	if len(lines) != 2 {
		t.Fatalf("호출 횟수 = %d, 원하는 값 2:\n%s", len(lines), argsBytes)
	}
	if !strings.Contains(lines[0], "--session-id "+res.SessionID) || strings.Contains(lines[0], "--resume") {
		t.Fatalf("첫 턴 인자 = %q, 원하는 값 --session-id %s", lines[0], res.SessionID)
	}
	if !strings.Contains(lines[1], "--resume "+res.SessionID) || strings.Contains(lines[1], "--session-id") {
		t.Fatalf("재시도 인자 = %q, 원하는 값 --resume %s", lines[1], res.SessionID)
	}
}
