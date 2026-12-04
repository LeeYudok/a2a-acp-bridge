package dispatch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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

	raw, err = d.CallTool(ctx, "a2a_send_message", map[string]any{"from_agent": "codex", "reply_to": q.MessageID,
		"content": "DECISION: 함\nEVIDENCE: internal/board/board.go:190 확인\nUNVERIFIED: 없음"})
	if err != nil {
		t.Fatal(err)
	}
	r := raw.(board.Message)
	if r.Intent != "reply" || r.TaskID != q.TaskID || r.ToAgent != "claude" || r.Score == nil || r.Score.Total != 4 || len(r.Warnings) != 0 {
		t.Fatalf("reply_to 답 = task %s to %s score %v warnings %v", r.TaskID, r.ToAgent, r.Score, r.Warnings)
	}

	raw, err = d.CallTool(ctx, "a2a_send_message", map[string]any{"from_agent": "codex", "to_agent": "claude", "intent": "reply", "content": "EVIDENCE: a.go:1\nUNVERIFIED: 없음"})
	if err != nil {
		t.Fatal(err)
	}
	if w := raw.(board.Message).Warnings; len(w) != 2 || w[0] != "contract: missing thread" || !strings.Contains(w[1], "reply_to") {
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

// verify 가 통과한 완료는 오케스트레이터가 실행한 검증 명령을 근거로 남기고 다시 묻지 않는다(#118)
func TestVerifiedCompletionRecordsEvidence(t *testing.T) {
	writeJobsOffContract(t, `{"require_evidence":true}`)
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "검증으로 끝내기", "verify": "true"})
	last := task.Messages[len(task.Messages)-1]
	if task.State != "completed" || task.Job.Attempts != 1 || !task.Job.Verified {
		t.Fatalf("결과 = %s/%d verified=%v", task.State, task.Job.Attempts, task.Job.Verified)
	}
	if last.Evidence != board.EvidencePresent || !strings.Contains(last.Content, "EVIDENCE: `true` 종료 코드 0") {
		t.Fatalf("검증 통과 답 근거 = %s, 내용 %q", last.Evidence, last.Content)
	}
}

// until_done 을 끈 에이전트 작업도 근거 없이 끝나면 되묻는다(#118). command 실행기만 예외다.
func TestSingleTurnJobStillAsksForEvidence(t *testing.T) {
	writeJobsOffContract(t, `{"require_evidence":true}`)
	d := newTestDispatcher(t, newMockPool(t))
	task := delegateAgy(t, d, map[string]any{"prompt": "한 번에 " + acptest.EvidenceOnAsk, "until_done": false})
	if task.State != "completed" || task.Job.Attempts != 2 || task.Messages[len(task.Messages)-1].Evidence != board.EvidencePresent {
		t.Fatalf("결과 = %s/%d", task.State, task.Job.Attempts)
	}
}

// command 실행기(일회성 CLI)는 완료 계약을 모르므로 근거를 되묻지 않는다(#118)
func TestCommandExecutorIsNotAskedForEvidence(t *testing.T) {
	writeJobsOffContract(t, `{"require_evidence":true}`)
	dir := t.TempDir()
	agentsFile := filepath.Join(dir, "agents.json")
	if err := os.WriteFile(agentsFile, []byte(`[{"id":"echoer","name":"Echoer","endpoint":"echo","executor":{"type":"command","command":["/bin/echo"]}}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_AGENTS_FILE", agentsFile)
	d := &Dispatcher{Board: board.New(filepath.Join(dir, "board.json")), DefaultCwd: dir, Caller: "codex"}
	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{"agent_id": "echoer", "prompt": "hello-cmd"})
	if err != nil {
		t.Fatal(err)
	}
	if res := raw.(CommandDelegateResult); !strings.HasPrefix(res.Response, "hello-cmd") {
		t.Fatalf("Response = %q, want hello-cmd(되묻기 없이 한 번에 끝)", res.Response)
	}
}

func TestSendReplyOperatorRequiresTrustedActor(t *testing.T) {
	writeJobsConfig(t, `{"message_contract":"warn"}`)
	d := newTestDispatcher(t, nil)
	q, err := d.Board.SendMessage("claude", "codex", "질문", "chat", "")
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"from_agent": "user", "reply_to": q.MessageID, "content": "답"}
	anonymous := WithPrivilegedActor(context.Background(), "")
	if _, err := d.CallTool(anonymous, "a2a_send_message", args); !errors.Is(err, board.ErrReplyNotAddressed) {
		t.Fatalf("payload operator = %v", err)
	}
	operator := WithPrivilegedActor(anonymous, board.OperatorAgent)
	raw, err := d.CallTool(operator, "a2a_send_message", args)
	if err != nil {
		t.Fatal(err)
	}
	if msg := raw.(board.Message); msg.FromAgent != board.OperatorAgent || msg.ToAgent != q.FromAgent {
		t.Fatalf("authenticated operator reply = %+v", msg)
	}
}

func TestSendMessageCancellationAndRequestReplay(t *testing.T) {
	writeJobsConfig(t, `{"message_contract":"warn"}`)
	d := newTestDispatcher(t, nil)
	q, err := d.Board.SendMessage("claude", "codex", "질문", "chat", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := board.WithMessageRequestKey(context.Background(), "test-session:42")
	args := map[string]any{"from_agent": "codex", "reply_to": q.MessageID, "content": "답"}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := d.CallTool(canceled, "a2a_send_message", args); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled send = %v", err)
	}
	first, err := d.CallTool(ctx, "a2a_send_message", args)
	if err != nil {
		t.Fatal(err)
	}
	second, err := d.CallTool(ctx, "a2a_send_message", args)
	if err != nil {
		t.Fatal(err)
	}
	task, err := d.Board.GetTask(q.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if first.(board.Message).MessageID != second.(board.Message).MessageID || len(task.Messages) != 2 {
		t.Fatalf("request replay added messages: %d", len(task.Messages))
	}
}

func TestVerifiedReplyPrioritizesExecutedCommand(t *testing.T) {
	reply := verifiedReply("EVIDENCE: 이슈 #118\nUNVERIFIED: 없음", "true")
	if board.EvidenceLevel(reply) != board.EvidencePresent || !strings.HasPrefix(reply, "EVIDENCE: `true` 종료 코드 0") {
		t.Fatalf("verified reply = %q", reply)
	}
}
