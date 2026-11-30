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
}
