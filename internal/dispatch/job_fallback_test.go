package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/acp/acptest"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// writeCards 는 테스트용 동적 에이전트 카드를 등록한다
func writeCards(t *testing.T, cards string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agents.json")
	if err := os.WriteFile(path, []byte(cards), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_AGENTS_FILE", path)
}

const finisherCard = `[{"id":"finisher","executor":{"type":"command","command":["sh","-c","cat >/dev/null; printf '넘겨받아 끝냄\nDOK3_DONE\n'"],"prompt_mode":"stdin"}}]`

func TestFallbackTakesOverAfterAttemptsExhausted(t *testing.T) {
	writeCards(t, finisherCard)
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{
		"prompt": "끝내기 " + acptest.EmptyPrompt, "max_attempts": float64(1), "fallback": []any{"finisher"},
	})
	last := task.Messages[len(task.Messages)-1].Content
	if task.State != "completed" || task.Assignee != "finisher" || task.Job.Agent != "finisher" || len(task.Job.Handoffs) != 1 || last != "넘겨받아 끝냄" {
		t.Fatalf("넘김 결과 = %s/%s/%s/%v, 응답 %q", task.State, task.Assignee, task.Job.Agent, task.Job.Handoffs, last)
	}
	if !strings.HasPrefix(task.Job.Handoffs[0], "agy→finisher: 완료 표시") {
		t.Fatalf("넘김 이력 = %v", task.Job.Handoffs)
	}
}

func TestRecoveryFallsBackWhenSessionIsGone(t *testing.T) {
	writeCards(t, finisherCard)
	d := newTestDispatcher(t, newMockPool(t))
	id := seedOrphan(t, d, board.ResumeSession, acptest.RejectLoad+"x", deadPID(t))
	_, _ = d.Board.UpdateTaskJob(id, nil, func(task *board.Task) error {
		task.Job.Fallback, task.Job.UntilDone = []string{"finisher"}, true
		return nil
	})
	if rep, err := d.RecoverJobs(); err != nil || len(rep.Resumed) != 1 {
		t.Fatalf("RecoverJobs = %+v, %v", rep, err)
	}
	d.Wait()
	task := mustTask(t, d, id)
	if task.State != "completed" || task.Job.Agent != "finisher" || len(task.Job.Handoffs) != 1 {
		t.Fatalf("복구 넘김 = %s/%s/%v", task.State, task.Job.Agent, task.Job.Handoffs)
	}
}

func TestFallbackListValidation(t *testing.T) {
	writeCards(t, finisherCard)
	d := newTestDispatcher(t, newMockPool(t))
	for _, fb := range []any{[]any{"nobody"}, []any{"finisher", "finisher"}, []any{"agy"}, "finisher, nobody"} {
		if _, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{"prompt": "x", "fallback": fb}); err == nil {
			t.Fatalf("잘못된 fallback %v 를 받아들임", fb)
		}
	}
}

func TestCodexJobContinuesUntilDoneMarker(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-codex")
	content := `#!/bin/sh
n=$(cat "$0.count" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$0.count"
echo "$n $*" | head -1 >> "$0.args"
printf '%s\n' '{"type":"thread.started","thread_id":"th-loop"}'
if [ "$n" -ge 2 ]; then
  printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"다 했음\nDOK3_DONE"}}'
else
  printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"절반"}}'
fi
`
	if err := os.WriteFile(script, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_CODEX_COMMAND", script)
	t.Setenv("A2A_CODEX_AGENT_ID", "")
	d := newTestDispatcher(t, nil)
	res, err := d.callDelegateCodex(context.Background(), map[string]any{"prompt": "끝까지"})
	if err != nil {
		t.Fatalf("Codex 위임 실패: %v", err)
	}
	task := mustTask(t, d, res.TaskID)
	if res.Response != "다 했음" || res.ThreadID != "th-loop" || task.Job.Attempts != 2 || task.State != "completed" {
		t.Fatalf("Codex 루프 = %q/%s/%d/%s", res.Response, res.ThreadID, task.Job.Attempts, task.State)
	}
	// 후속 턴도 시작할 때 정한 샌드박스(workspace-write)를 써야 한다
	args, _ := os.ReadFile(script + ".args")
	if strings.Count(string(args), "workspace-write") != 2 || strings.Contains(string(args), "read-only") {
		t.Fatalf("Codex 샌드박스가 바뀜:\n%s", args)
	}
}

func TestCodexFallsBackToAgyWithoutLeakingSandboxAsMode(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-codex")
	body := "#!/bin/sh\nprintf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"th-x\"}'\nprintf '%s\\n' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"절반만\"}}'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_CODEX_COMMAND", script)
	t.Setenv("A2A_CODEX_AGENT_ID", "")
	writeCards(t, `[{"id":"agy","availability":"limited"}]`) // executor 없는 덮어쓰기 카드도 패닉 없이 처리한다
	d := newTestDispatcher(t, newMockPool(t))
	res, err := d.callDelegateCodex(context.Background(), map[string]any{"prompt": "끝내", "max_attempts": float64(1), "fallback": []any{"agy"}})
	if err != nil {
		t.Fatalf("Codex 위임 실패: %v", err)
	}
	task := mustTask(t, d, res.TaskID)
	if task.State != "completed" || task.Job.Agent != "agy" || task.Job.Mode != "" || res.Agent != "agy" {
		t.Fatalf("Codex→agy 넘김 = %s/%s/mode %q/%s", task.State, task.Job.Agent, task.Job.Mode, res.Agent)
	}
}

func TestManualResumeStillFallsBackDuringRun(t *testing.T) {
	writeCards(t, finisherCard)
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{
		"prompt": "끝내기 " + acptest.EmptyPrompt, "max_attempts": float64(1), "fallback": []any{"finisher"}, "resume": "manual",
	})
	if task.State != "completed" || task.Job.Agent != "finisher" {
		t.Fatalf("manual 넘김 = %s/%s", task.State, task.Job.Agent)
	}
}

func TestDeadlineWithoutSessionHandsOffOnRecovery(t *testing.T) {
	writeCards(t, finisherCard)
	writeFakeClaude(t, "sleep 5\n")
	d := newTestDispatcher(t, nil)
	d.AsyncTimeout = 300 * time.Millisecond
	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_claude", map[string]any{"prompt": "느림", "async": true, "fallback": []any{"finisher"}})
	if err != nil {
		t.Fatal(err)
	}
	d.Wait()
	id := raw.(ClaudeDelegateResult).TaskID
	if task := mustTask(t, d, id); task.State != "working" || task.Job.Phase != board.JobSuspended {
		t.Fatalf("보류 = %s/%s, 원하는 값 working/suspended", task.State, task.Job.Phase)
	}
	d.AsyncTimeout = 0
	if rep, _ := d.RecoverJobs(); len(rep.Resumed) != 1 {
		t.Fatalf("복구가 넘기지 않음: %+v", rep)
	}
	d.Wait()
	if task := mustTask(t, d, id); task.State != "completed" || task.Job.Agent != "finisher" {
		t.Fatalf("넘김 = %s/%s", task.State, task.Job.Agent)
	}
}

func TestPiDeterministicSessionIsRecordedBeforeFirstTurn(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-pi")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 5\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeCards(t, `[{"id":"pi","executor":{"type":"pi","command":["`+script+`"]}}]`)
	d := newTestDispatcher(t, nil)
	d.AsyncTimeout = 300 * time.Millisecond
	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{"agent_id": "pi", "prompt": "느림", "async": true})
	if err != nil {
		t.Fatal(err)
	}
	d.Wait()
	task := mustTask(t, d, raw.(PiDelegateResult).TaskID)
	if !strings.HasPrefix(task.SessionRef, "a2a-pi-") || task.Job.Phase != board.JobSuspended {
		t.Fatalf("Pi 세션 = %q/%s", task.SessionRef, task.Job.Phase)
	}
}

func TestReadOnlyJobStaysReadOnlyAcrossHandoffs(t *testing.T) {
	writeCards(t, `[{"id":"pi","executor":{"type":"pi","command":["pi"]}}]`) // 개발 머신의 agents.json 에 기대지 않는다
	writeFakeClaude(t, `printf '{"type":"result","is_error":false,"result":"검토 끝\\nDOK3_DONE","session_id":"s-ro"}'`+"\n")
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{
		"prompt": "검토 " + acptest.EmptyPrompt, "mode": "plan", "max_attempts": float64(1), "fallback": []any{"claude"},
	})
	if task.State != "completed" || task.Job.Agent != "claude" || !task.Job.ReadOnly {
		t.Fatalf("넘김 = %s/%s/read_only %v", task.State, task.Job.Agent, task.Job.ReadOnly)
	}
	if _, mode, err := d.backendFor("claude", *task.Job); err != nil || mode != "plan" {
		t.Fatalf("넘긴 뒤 Claude 권한 = %q (%v), 원하는 값 plan", mode, err)
	}
	if _, sandbox, _ := d.backendFor("pi", *task.Job); sandbox != "read-only" {
		t.Fatalf("2차 넘김 Pi 샌드박스 = %q, 원하는 값 read-only", sandbox)
	}
}

func writeJobsConfig(t *testing.T, body string) {
	t.Helper()
	// 가짜 에이전트는 EVIDENCE 없이 답하므로 따로 정하지 않았으면 근거 되묻기(#95)를 끈다
	if !strings.Contains(body, "require_evidence") {
		if rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(body), "{")); rest == "}" {
			body = `{"require_evidence":false}`
		} else {
			body = `{"require_evidence":false,` + rest
		}
	}
	path := filepath.Join(t.TempDir(), "jobs.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_JOBS_FILE", path)
}

// writeJobsOffContract 는 계약 검사를 off 로 둔 jobs.json 을 적는다(#98). 계약 외 조건을 시험하는
// 기존 위임 시험이 enforce 기본값에 걸리지 않게 하는 공통 편의다. rest 는 jobs.json 의 나머지 칸이다.
// 계약 자체 시험은 TestPromptContract* 가 맡는다.
func writeJobsOffContract(t *testing.T, rest string) {
	t.Helper()
	// 계약 동작 검사가 아닌 테스트는 EVIDENCE 계약 부속서(#98)가 검사 방해를 안 하게 근거 되묻기(#95)도 끈다
	path := filepath.Join(t.TempDir(), "jobs.json")
	pairs := []string{`"prompt_contract":"off"`}
	if !strings.Contains(rest, "require_evidence") {
		pairs = append(pairs, `"require_evidence":false`)
	}
	if inner := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(rest), "{"), "}"); strings.TrimSpace(inner) != "" {
		pairs = append(pairs, strings.TrimSpace(inner))
	}
	body := "{" + strings.Join(pairs, ",") + "}"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_JOBS_FILE", path)
}

func TestDefaultFallbackChainAppliesWhenNotGiven(t *testing.T) {
	writeCards(t, finisherCard)
	writeJobsOffContract(t, `{"default_fallback":["agy","nobody","finisher"],"max_attempts":1}`)
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "끝내기 " + acptest.EmptyPrompt})
	if task.State != "completed" || task.Job.Agent != "finisher" || task.Job.MaxAttempts != 1 {
		t.Fatalf("기본 체인 = %s/%s/max %d", task.State, task.Job.Agent, task.Job.MaxAttempts)
	}
	if got := task.Job.Handoffs; len(got) != 1 || !strings.HasPrefix(got[0], "agy→finisher") {
		t.Fatalf("넘김 이력 = %v (위임 대상 agy 와 실행 불가 nobody 는 빠져야 함)", got)
	}
}

func TestExplicitFallbackOffDisablesDefaultChain(t *testing.T) {
	writeCards(t, finisherCard)
	writeJobsOffContract(t, `{"default_fallback":["finisher"]}`)
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "끄기 " + acptest.EmptyPrompt, "max_attempts": float64(1), "fallback": "none"})
	if task.State != "input-required" || task.Job.Agent != "agy" || len(task.Job.Fallback) != 0 {
		t.Fatalf("fallback none = %s/%s/%v", task.State, task.Job.Agent, task.Job.Fallback)
	}
}

func TestBrokenJobsConfigIsAnError(t *testing.T) {
	writeJobsOffContract(t, `{"default_fallback":`)
	d := newTestDispatcher(t, newMockPool(t))
	if _, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{"prompt": "x"}); err == nil || !strings.Contains(err.Error(), "jobs.json") {
		t.Fatalf("깨진 jobs.json 을 받아들임: %v", err)
	}
}
