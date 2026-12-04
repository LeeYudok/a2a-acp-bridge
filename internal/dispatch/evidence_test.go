package dispatch

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3orchestrator/internal/acp/acptest"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// 위임 작업의 최종 답에 EVIDENCE 가 없으면 같은 세션에서 근거를 다시 요구한다(#95 할 일 2)
func TestJobAsksForEvidenceBeforeCompleting(t *testing.T) {
	writeJobsOffContract(t, `{"require_evidence":true}`)
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "근거 붙이기 " + acptest.EvidenceOnAsk})
	last := task.Messages[len(task.Messages)-1]
	if task.State != "completed" || task.Job.Attempts != 2 {
		t.Fatalf("결과 = %s/%d, want completed/2", task.State, task.Job.Attempts)
	}
	if last.Evidence != board.EvidencePresent || !strings.Contains(last.Content, "EVIDENCE:") {
		t.Fatalf("최종 답 근거 = %s, 내용 %q", last.Evidence, last.Content)
	}
}

func TestJobWithoutEvidenceStopsForHuman(t *testing.T) {
	writeJobsOffContract(t, `{"require_evidence":true}`)
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "근거 없이 끝내기", "max_attempts": float64(2), "fallback": "none"})
	if task.State != "input-required" || !strings.Contains(task.Job.LastError, "EVIDENCE") {
		t.Fatalf("결과 = %s, last_error %q", task.State, task.Job.LastError)
	}
}

func TestRequireEvidenceFalseCompletesInOneTurn(t *testing.T) {
	writeJobsOffContract(t, `{"require_evidence":true}`)
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "근거 검사 끄기", "require_evidence": false})
	if task.State != "completed" || task.Job.Attempts != 1 || !task.Job.SkipEvidence {
		t.Fatalf("결과 = %s/%d skip=%v", task.State, task.Job.Attempts, task.Job.SkipEvidence)
	}
	if last := task.Messages[len(task.Messages)-1]; last.Evidence != board.EvidenceMissing {
		t.Fatalf("근거 없는 최종 답 표시 = %q, want missing", last.Evidence)
	}
}

func TestSendMessageContractModesAndReplyTo(t *testing.T) {
	ctx := context.Background()
	t.Cleanup(func() { _ = board.SetMessageContract(board.ContractWarn) })
	writeJobsOffContract(t, `{"message_contract":"warn"}`)
	d := newTestDispatcher(t, nil)
	raw, err := d.CallTool(ctx, "a2a_send_message", map[string]any{"from_agent": "claude", "to_agent": "codex", "intent": "delegate", "content": "이거 해 줘"})
	if err != nil {
		t.Fatal(err)
	}
	q := raw.(board.Message)
	if len(q.ContractMissing) != 5 || len(q.Warnings) != 1 || !strings.HasPrefix(q.Warnings[0], "contract: missing goal") {
		t.Fatalf("warn 결과 = missing %v warnings %v", q.ContractMissing, q.Warnings)
	}

	raw, err = d.CallTool(ctx, "a2a_send_message", map[string]any{"from_agent": "codex", "intent": "reply", "reply_to": q.MessageID,
		"content": "DECISION: 함\nEVIDENCE: internal/board/board.go:190 확인\nUNVERIFIED: 없음"})
	if err != nil {
		t.Fatal(err)
	}
	r := raw.(board.Message)
	if r.TaskID != q.TaskID || r.ToAgent != "claude" || r.Score == nil || r.Score.Total != 4 || len(r.Warnings) != 0 {
		t.Fatalf("reply_to 답 = task %s to %s score %v warnings %v", r.TaskID, r.ToAgent, r.Score, r.Warnings)
	}

	raw, err = d.CallTool(ctx, "a2a_send_message", map[string]any{"from_agent": "codex", "to_agent": "claude", "intent": "reply", "content": "EVIDENCE: a.go:1\nUNVERIFIED: 없음"})
	if err != nil {
		t.Fatal(err)
	}
	if w := raw.(board.Message).Warnings; len(w) != 1 || !strings.Contains(w[0], "reply_to") {
		t.Fatalf("스레드 없는 reply 경고 = %v", w)
	}

	if _, err := d.CallTool(ctx, "a2a_send_message", map[string]any{"from_agent": "codex", "intent": "reply", "reply_to": q.MessageID, "task_id": "task-other", "content": "x"}); err == nil {
		t.Fatal("reply_to 와 다른 task_id 를 받아들였다")
	}

	writeJobsOffContract(t, `{"message_contract":"enforce"}`)
	if _, err := d.CallTool(ctx, "a2a_send_message", map[string]any{"from_agent": "codex", "to_agent": "claude", "intent": "review", "content": "LGTM"}); !errors.Is(err, board.ErrContractMissing) {
		t.Fatalf("enforce 에서 근거 없는 review = %v", err)
	}
	if _, err := d.CallTool(ctx, "a2a_send_message", map[string]any{"from_agent": "codex", "to_agent": "claude", "intent": "chat", "content": "안녕"}); err != nil {
		t.Fatalf("enforce 에서도 chat 은 보낸다: %v", err)
	}

	writeJobsOffContract(t, `{"message_contract":"bogus"}`)
	raw, err = d.CallTool(ctx, "a2a_send_message", map[string]any{"from_agent": "codex", "to_agent": "claude", "intent": "chat", "content": "설정이 틀려도 보낸다"})
	if err != nil || len(raw.(board.Message).Warnings) != 1 {
		t.Fatalf("틀린 jobs.json 에서 전송 = %v, %v", raw, err)
	}
}
