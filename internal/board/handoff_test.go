package board

import (
	"errors"
	"path/filepath"
	"testing"
)

func seedHandoffTask(t *testing.T, b *Board, agent, runner string) string {
	t.Helper()
	task, err := b.UpsertTask("user", agent, "이슈 #106 작업", "working", "", "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.UpdateTaskJob(task.TaskID, &TaskJob{
		Agent: agent, Prompt: "이슈 #106 구현", Cwd: t.TempDir(),
		Resume: ResumeSession, Phase: JobRunning, MaxAttempts: 3, Runner: runner,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return task.TaskID
}

func TestBeginJobHandoffIdempotentAndDuplicate(t *testing.T) {
	b := New(filepath.Join(t.TempDir(), "board.json"))
	taskID := seedHandoffTask(t, b, "codex", "r1")

	rec1, reused, err := b.BeginJobHandoff(taskID, "r1", HandoffRecord{
		FromAgent: "codex", TriggerMetric: "context", TriggerReason: "context remaining 15%",
	})
	if err != nil || reused || rec1.ID == "" || rec1.Status != HandoffPreparing {
		t.Fatalf("첫 인계 시작 = (%+v, reused=%v, err=%v)", rec1, reused, err)
	}
	// 반복 임계값 신호는 같은 ID 를 재사용하고 중복 인계를 만들지 않는다
	rec2, reused2, err := b.BeginJobHandoff(taskID, "r1", HandoffRecord{
		FromAgent: "codex", TriggerMetric: "context", TriggerReason: "duplicate signal",
	})
	if err != nil || !reused2 || rec2.ID != rec1.ID {
		t.Fatalf("중복 신호 재사용 = (%+v, reused=%v, err=%v), want ID %s", rec2, reused2, err, rec1.ID)
	}
	if _, err := b.RecordHandoffOffer(taskID, rec1.ID, "claude", "msg-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.RespondJobHandoff(taskID, rec1.ID, "claude", true, "인수함"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.CompleteJobHandoff(taskID, "r1", rec1.ID, func(task *Task, _ *HandoffRecord) {
		task.Assignee, task.Job.Agent, task.Job.Phase = "claude", "claude", JobRunning
	}); err != nil {
		t.Fatal(err)
	}
	// 완료 뒤 이전 담당자의 중복 신호는 ErrHandoffDuplicate 로 거절된다
	if _, _, err := b.BeginJobHandoff(taskID, "r1", HandoffRecord{FromAgent: "codex"}); !errors.Is(err, ErrHandoffDuplicate) {
		t.Fatalf("완료 뒤 중복 인계 오류 = %v, want ErrHandoffDuplicate", err)
	}
}

func TestRespondJobHandoffRejectsLateAckAndDeclineReoffers(t *testing.T) {
	b := New(filepath.Join(t.TempDir(), "board.json"))
	taskID := seedHandoffTask(t, b, "codex", "r1")

	rec, _, err := b.BeginJobHandoff(taskID, "r1", HandoffRecord{FromAgent: "codex", TriggerMetric: "account"})
	if err != nil {
		t.Fatal(err)
	}
	// 후보 1 거절 -> 상태가 preparing 으로 돌아가 후보 2 에 제안 가능
	if _, err := b.RecordHandoffOffer(taskID, rec.ID, "cand1", "msg-1"); err != nil {
		t.Fatal(err)
	}
	afterDecline, err := b.RespondJobHandoff(taskID, rec.ID, "cand1", false, "바쁨")
	if err != nil || afterDecline.Status != HandoffPreparing || afterDecline.OfferedTo != "" {
		t.Fatalf("거절 뒤 상태 = %+v, err=%v", afterDecline, err)
	}
	// 후보 2 에 제안 중 후보 1 의 늦은 수신 확인이 도착하면 ErrHandoffStale 로 거절된다
	if _, err := b.RecordHandoffOffer(taskID, rec.ID, "cand2", "msg-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.RespondJobHandoff(taskID, rec.ID, "cand1", true, "늦은 수락"); !errors.Is(err, ErrHandoffStale) {
		t.Fatalf("늦은 수락 오류 = %v, want ErrHandoffStale", err)
	}
	// 후보 2 수락 및 완료 뒤에도 늦은 수락은 ErrHandoffClosed 로 거절된다
	if _, err := b.RespondJobHandoff(taskID, rec.ID, "cand2", true, "인수"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.CompleteJobHandoff(taskID, "r1", rec.ID, func(task *Task, _ *HandoffRecord) {
		task.Assignee, task.Job.Agent, task.Job.Phase = "cand2", "cand2", JobRunning
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.RespondJobHandoff(taskID, rec.ID, "cand1", true, "종료 뒤 수락"); !errors.Is(err, ErrHandoffClosed) {
		t.Fatalf("종료 뒤 늦은 수락 오류 = %v, want ErrHandoffClosed", err)
	}
}
