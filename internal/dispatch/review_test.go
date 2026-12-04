package dispatch

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3orchestrator/internal/acp/acptest"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// reviewCard 는 리뷰용 가짜 에이전트다. 자식 프로세스가 받은 환경변수와 프롬프트를 적어 두고,
// DOK3_DONE 으로 끝난다. 임시 폴더(TMPDIR·GOCACHE)가 실제로 쓰기 가능한지도 그 자리에서 확인한다.
const reviewCard = `[{"id":"reviewer","executor":{"type":"command","command":[
  "sh","-c","cat > \"$A2A_TEST_PROMPT_LOG\"; printf 'TMP=%s GOCACHE=%s TMPWRITE=%s\\n' \"$TMPDIR\" \"$GOCACHE\" \"$( : > \"$TMPDIR/probe\" && echo ok || echo denied )\" > \"$A2A_TEST_ENV_LOG\"; printf '리뷰 결과\\nEVIDENCE: 오케스트레이터 검증 출력 확인\\nDOK3_DONE\\n'"
],"prompt_mode":"stdin"}}]`

// setupReview 는 리뷰 위임 한 건을 돌릴 수 있게 보드·에이전트·로그 경로를 준비한다.
func setupReview(t *testing.T) (d *Dispatcher, dir, promptLog, envLog string) {
	t.Helper()
	dir = t.TempDir()
	promptLog = filepath.Join(dir, "prompt.log")
	envLog = filepath.Join(dir, "env.log")
	t.Setenv("A2A_TEST_PROMPT_LOG", promptLog)
	t.Setenv("A2A_TEST_ENV_LOG", envLog)
	writeCards(t, reviewCard)
	writeJobsOffContract(t, `{"require_evidence":false}`)
	d = &Dispatcher{Board: board.New(filepath.Join(dir, "board.json")), DefaultCwd: dir}
	return d, dir, promptLog, envLog
}

// 리뷰(읽기 전용) 위임에 오케스트레이터가 직접 실행한 검증 출력이 근거로 붙는다(#96 할 일 1·2).
func TestReviewDelegationRunsVerifyAndFeedsEvidence(t *testing.T) {
	d, _, promptLog, _ := setupReview(t)
	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{
		"agent_id": "reviewer", "prompt": "리뷰 대상 확인", "sandbox": "read-only",
		"verify": "echo REVIEW_EVIDENCE_MARK; echo raced-one; echo raced-two",
	})
	if err != nil {
		t.Fatalf("리뷰 위임 실패: %v", err)
	}
	d.Wait()
	task := mustTask(t, d, raw.(CommandDelegateResult).TaskID)
	if task.State != "completed" || !task.Job.ReadOnly {
		t.Fatalf("결과 = %s, read_only=%v", task.State, task.Job.ReadOnly)
	}
	prompt, err := os.ReadFile(promptLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompt), "REVIEW_EVIDENCE_MARK") || !strings.Contains(string(prompt), "리뷰 실행 모드(#96)") {
		t.Fatalf("리뷰 프롬프트에 검증 근거·실행 모드 안내가 없다:\n%s", prompt)
	}
	if strings.Contains(string(prompt), "TMPWRITE") {
		t.Fatal("프롬프트에 환경 점검 출력이 섞였다")
	}
}

// 리뷰 작업의 자식 프로세스는 작업별 임시 폴더를 받고, 그 폴더에 실제로 쓸 수 있다(#96 할 일 1).
func TestReviewDelegationOpensScratchDirectory(t *testing.T) {
	d, dir, _, envLog := setupReview(t)
	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{
		"agent_id": "reviewer", "prompt": "임시 폴더 확인", "sandbox": "read-only",
	})
	if err != nil {
		t.Fatalf("리뷰 위임 실패: %v", err)
	}
	d.Wait()
	task := mustTask(t, d, raw.(CommandDelegateResult).TaskID)
	env, err := os.ReadFile(envLog)
	if err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Join("review", task.TaskID)
	sharedCache := filepath.Join("review", "gocache")
	line := string(env)
	if !strings.Contains(line, scratch) || !strings.Contains(line, sharedCache) || !strings.Contains(line, "TMPWRITE=ok") {
		t.Fatalf("임시 폴더 환경이 아니다:\n%s", line)
	}
	if _, err := os.Stat(filepath.Join(dir, "review", task.TaskID)); err != nil {
		t.Fatalf("리뷰 임시 폴더가 없다: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "review", "gocache")); err != nil {
		t.Fatalf("리뷰 공유 캐시 폴더가 없다: %v", err)
	}
}

// 검증 명령이 없으면 근거가 없다는 사실을 UNVERIFIED 로 적게 안내한다(#96).
func TestReviewWithoutVerifyAsksForUnverifiedNote(t *testing.T) {
	d, _, promptLog, _ := setupReview(t)
	if _, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{
		"agent_id": "reviewer", "prompt": "검증 없는 리뷰", "sandbox": "read-only",
	}); err != nil {
		t.Fatalf("리뷰 위임 실패: %v", err)
	}
	d.Wait()
	prompt, err := os.ReadFile(promptLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompt), "UNVERIFIED:") || strings.Contains(string(prompt), "오케스트레이터가 직접 실행한 검증(리뷰 근거)") {
		t.Fatalf("검증 없는 리뷰 안내 = %s", prompt)
	}
}

// 검증 명령이 실패해 근거를 못 만들고 답에도 EVIDENCE 가 없으면, 시도를 다 쓰지 않고 input-required 로 멈춘다(#96 할 일 3).
func TestReviewStopsForHumanWhenEvidenceFails(t *testing.T) {
	dir := t.TempDir()
	// 근거 없이(and - end) 답하고 EVIDENCE 도 쓰지 않는 리뷰 에이전트
	writeCards(t, `[{"id":"noevi","executor":{"type":"command","command":["sh","-c","cat >/dev/null; printf '리뷰했습니다\\nDOK3_DONE\\n'"],"prompt_mode":"stdin"}}]`)
	writeJobsOffContract(t, `{"require_evidence":true,"max_attempts":5}`)
	d := &Dispatcher{Board: board.New(filepath.Join(dir, "board.json")), DefaultCwd: dir}
	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{
		"agent_id": "noevi", "prompt": "근거 없는 리뷰", "sandbox": "read-only", "verify": "exit 1",
	})
	if err != nil {
		t.Fatalf("리뷰 위임 실패: %v", err)
	}
	d.Wait()
	task := mustTask(t, d, raw.(CommandDelegateResult).TaskID)
	if task.State != "input-required" || task.Job.Phase != board.JobInterrupted {
		t.Fatalf("결과 = %s/%s, 원하는 값 input-required/interrupted (max_attempts 5 중 %d회)", task.State, task.Job.Phase, task.Job.Attempts)
	}
	if task.Job.Attempts > 1 {
		t.Fatalf("근거 수집 실패에 시도를 %d회 썼다. 한 번만 쓰고 사람에게 넘겨야 한다", task.Job.Attempts)
	}
	if !strings.Contains(task.Job.LastError, "리뷰 근거 수집 실패") {
		t.Fatalf("last_error = %q", task.Job.LastError)
	}
}

// 리뷰가 아니면(쓰기 작업) 같은 실패에도 시도 횟수를 그대로 쓴다. 리뷰 전용 동작임을 고정한다(#96).
func TestWriteJobKeepsAttemptsWhenVerifyFails(t *testing.T) {
	writeCards(t, reviewCard)
	writeJobsOffContract(t, `{"require_evidence":false,"max_attempts":2}`)
	dir := t.TempDir()
	t.Setenv("A2A_TEST_PROMPT_LOG", filepath.Join(dir, "p.log"))
	t.Setenv("A2A_TEST_ENV_LOG", filepath.Join(dir, "e.log"))
	d := &Dispatcher{Board: board.New(filepath.Join(dir, "board.json")), DefaultCwd: dir}
	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{
		"agent_id": "reviewer", "prompt": "쓰기 작업", "sandbox": "workspace-write", "verify": "exit 1",
	})
	// 쓰기 작업은 verify 실패를 그대로 오류로 돌려준다(리뷰가 아니라서 근거로 봐주지 않는다).
	if err == nil {
		t.Fatal("쓰기 작업의 verify 실패가 오류로 오지 않았다")
	}
	taskID := ""
	if res, ok := raw.(CommandDelegateResult); ok {
		taskID = res.TaskID
	}
	if taskID == "" {
		t.Skip("결과에 작업 ID 가 없어 보드 확인을 건너뛴다")
	}
	task := mustTask(t, d, taskID)
	if task.Job.ReadOnly || task.Job.Attempts < 2 {
		t.Fatalf("쓰기 작업이 리뷰 모드로 줄었다: read_only=%v attempts=%d", task.Job.ReadOnly, task.Job.Attempts)
	}
}

// 리뷰 답에 이미 EVIDENCE 가 있으면 검증 명령이 실패해도 시도를 더 쓰지 않고 끝낸다(#96).
func TestReviewWithEvidenceCompletesDespiteVerifyFailure(t *testing.T) {
	dir := t.TempDir()
	writeCards(t, `[{"id":"evi","executor":{"type":"command","command":["sh","-c","cat >/dev/null; printf 'EVIDENCE: internal/dispatch/review.go:1 확인\\nUNVERIFIED: 없음\\nDOK3_DONE\\n'"],"prompt_mode":"stdin"}}]`)
	writeJobsOffContract(t, `{"require_evidence":true,"max_attempts":3}`)
	d := &Dispatcher{Board: board.New(filepath.Join(dir, "board.json")), DefaultCwd: dir}
	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{
		"agent_id": "evi", "prompt": "근거 있는 리뷰", "sandbox": "read-only", "verify": "exit 1",
	})
	if err != nil {
		t.Fatalf("리뷰 위임 실패: %v", err)
	}
	d.Wait()
	task := mustTask(t, d, raw.(CommandDelegateResult).TaskID)
	if task.State != "completed" || task.Job.Attempts != 1 {
		t.Fatalf("결과 = %s/%d, 원하는 값 completed/1", task.State, task.Job.Attempts)
	}
}

// 테스트 실행 자체가 근거가 되어, ACP 읽기 전용 리뷰도 검증 출력을 프롬프트로 받는다(#96 판정 기준).
func TestReviewDelegationEvidenceReachesAgyPrompt(t *testing.T) {
	promptLog := filepath.Join(t.TempDir(), "agy-prompt.log")
	acptest.LogPrompts(t, promptLog)
	writeJobsOffContract(t, `{"require_evidence":false}`)
	d := newTestDispatcher(t, newMockPool(t))
	r, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{
		"prompt": "리뷰하라", "sandbox": "read-only", "verify": "echo ACP_REVIEW_EVIDENCE",
	})
	if err != nil {
		t.Fatalf("리뷰 위임 실패: %v", err)
	}
	d.Wait()
	task := mustTask(t, d, r.(AgyDelegateResult).TaskID)
	if task.State != "completed" {
		t.Fatalf("결과 = %s", task.State)
	}
	prompts, err := os.ReadFile(promptLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompts), "ACP_REVIEW_EVIDENCE") {
		t.Fatalf("ACP 리뷰 프롬프트에 검증 출력이 없다:\n%s", prompts)
	}
}

// 테스트가 실패해 출력을 남긴 경우는 실패 자체가 리뷰 근거이므로 "근거 수집 실패"로 표기하지 않는다(#96).
func TestReviewTestFailureWithOutputIsValidEvidence(t *testing.T) {
	d, _, promptLog, _ := setupReview(t)
	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{
		"agent_id": "reviewer", "prompt": "실패 테스트 리뷰", "sandbox": "read-only",
		"verify": "echo '--- FAIL: TestBroken'; exit 1",
	})
	if err != nil {
		t.Fatalf("리뷰 위임 실패: %v", err)
	}
	d.Wait()
	task := mustTask(t, d, raw.(CommandDelegateResult).TaskID)
	if task.State != "completed" || task.Job.Attempts != 1 {
		t.Fatalf("결과 = %s/%d, 원하는 값 completed/1", task.State, task.Job.Attempts)
	}
	prompt, err := os.ReadFile(promptLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompt), "--- FAIL: TestBroken") {
		t.Fatalf("테스트 실패 출력이 프롬프트에 없다:\n%s", prompt)
	}
	last := task.Messages[len(task.Messages)-1].Content
	if strings.Contains(last, "리뷰 근거 수집 실패") {
		t.Fatalf("테스트 실패 출력이 확보됐는데 근거 수집 실패로 표기됐다:\n%s", last)
	}
}

// 검증 명령 자체가 실행 불가(종료 코드 127)면 stderr 출력이 있어도 근거 수집 실패로 보고 1회에 사람 확인으로 넘긴다(#96).
func TestReviewCommandNotFoundStopsForHuman(t *testing.T) {
	dir := t.TempDir()
	writeCards(t, `[{"id":"noevi","executor":{"type":"command","command":["sh","-c","cat >/dev/null; printf '리뷰했습니다\\nDOK3_DONE\\n'"],"prompt_mode":"stdin"}}]`)
	writeJobsOffContract(t, `{"require_evidence":true,"max_attempts":5}`)
	d := &Dispatcher{Board: board.New(filepath.Join(dir, "board.json")), DefaultCwd: dir}
	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{
		"agent_id": "noevi", "prompt": "없는 명령 리뷰", "sandbox": "read-only",
		"verify": "nonexistent_dok3_review_cmd_96",
	})
	if err != nil {
		t.Fatalf("리뷰 위임 실패: %v", err)
	}
	d.Wait()
	task := mustTask(t, d, raw.(CommandDelegateResult).TaskID)
	if task.State != "input-required" || task.Job.Phase != board.JobInterrupted || task.Job.Attempts > 1 {
		t.Fatalf("결과 = %s/%s (%d회), 원하는 값 input-required/interrupted (1회)", task.State, task.Job.Phase, task.Job.Attempts)
	}
	if !strings.Contains(task.Job.LastError, "검증 명령 실행 불가") {
		t.Fatalf("last_error = %q", task.Job.LastError)
	}
}
