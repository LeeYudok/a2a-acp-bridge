package dispatch

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/notify"
)

type handoffTestNotifier struct {
	mu     sync.Mutex
	events []notify.Event
}

func (n *handoffTestNotifier) Name() string { return "handoff-test" }
func (n *handoffTestNotifier) Notify(_ context.Context, ev notify.Event) error {
	n.mu.Lock()
	n.events = append(n.events, ev)
	n.mu.Unlock()
	return nil
}

func (n *handoffTestNotifier) list() []notify.Event {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make([]notify.Event, len(n.events))
	copy(out, n.events)
	return out
}

func TestHandoffReceiverRejectionMovesToNextCandidate(t *testing.T) {
	writeCards(t, `[
		{"id":"cand1","executor":{"type":"command","command":["sh","-c","cat >/dev/null; echo SHOULD_NOT_RUN; exit 9"],"prompt_mode":"stdin"}},
		{"id":"cand2","executor":{"type":"command","command":["sh","-c","cat >/dev/null; printf '후보2 완료\\nDOK3_DONE\\n'"],"prompt_mode":"stdin"}}
	]`)
	writeFakeCodexScript(t, `
printf '%s\n' '{"type":"thread.started","thread_id":"th-rej"}'
printf '%s\n' '{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":90000},"model_context_window":100000}}}'
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"인계 필요"}}'
`)
	d := newTestDispatcher(t, nil)
	if _, err := d.Board.ClaimCoordinator("codex", 0, time.Hour, "지휘자", []string{"codex", "cand1", "cand2"}, false); err != nil {
		t.Fatal(err)
	}
	d.HandoffAcceptor = func(_ context.Context, offer HandoffOffer) (bool, string) {
		if offer.Candidate == "cand1" {
			return false, "다른 작업 진행 중"
		}
		return true, "인수 가능"
	}
	res, err := d.callDelegateCodex(context.Background(), map[string]any{
		"prompt": "이슈 #106 수신 거절 테스트", "fallback": []any{"cand1", "cand2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	task := mustTask(t, d, res.TaskID)
	h := task.Job.Handoff
	if task.State != "completed" || task.Job.Agent != "cand2" || h == nil || len(h.Attempts) != 2 {
		t.Fatalf("수신 거절 뒤 재시도 실패: state=%s agent=%s handoff=%+v", task.State, task.Job.Agent, h)
	}
	if h.Attempts[0].Candidate != "cand1" || h.Attempts[0].Accepted || h.Attempts[1].Candidate != "cand2" || !h.Attempts[1].Accepted {
		t.Fatalf("인계 시도 기록 = %+v", h.Attempts)
	}
	lease, _ := d.Board.GetCoordinator()
	if lease == nil || lease.Leader != "cand2" || lease.Term != 2 {
		t.Fatalf("지휘권 = %+v, want cand2@2", lease)
	}
}

func TestHandoffNoCandidatePreservesRecordAndNotifiesUser(t *testing.T) {
	repo := initGitTestRepo(t)
	writeJobsOffContract(t, `{"notify":{"enabled":true,"backend":"notify_queue","on":["input-required"]}}`)
	writeCards(t, `[{"id":"busy","availability":"limited","executor":{"type":"command","command":["sh","-c","echo no"],"prompt_mode":"stdin"}}]`)
	writeFakeCodexScript(t, `
printf 'package app\n// preserved work\n' > app.go
printf '%s\n' '{"type":"thread.started","thread_id":"th-none"}'
printf '%s\n' '{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":92000},"model_context_window":100000}}}'
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"후보 없음 테스트"}}'
`)
	recNotify := &handoffTestNotifier{}
	d := newTestDispatcher(t, nil)
	d.Notifier = recNotify
	if _, err := d.Board.ClaimCoordinator("codex", 0, time.Hour, "지휘자", []string{"codex", "busy"}, false); err != nil {
		t.Fatal(err)
	}
	res, err := d.callDelegateCodex(context.Background(), map[string]any{
		"prompt": "이슈 #106 후보 부재 테스트", "cwd": repo, "fallback": []any{"busy"},
	})
	if err != nil {
		t.Fatal(err)
	}
	d.Wait()
	task := mustTask(t, d, res.TaskID)
	h := task.Job.Handoff
	if task.State != "input-required" || h == nil || h.Status != board.HandoffNoCandidate || h.CheckpointCommit == "" {
		t.Fatalf("후보 부재 상태 = %s, handoff=%+v", task.State, h)
	}
	lease, _ := d.Board.GetCoordinator()
	if lease == nil || lease.Leader != "codex" || lease.Term != 1 {
		t.Fatalf("후보 부재인데 지휘권이 변경됨: %+v", lease)
	}
	inbox, _ := d.Board.ReceiveInbox("user", false, false, 20, false)
	if len(inbox.Messages) == 0 || !strings.Contains(inbox.Messages[len(inbox.Messages)-1].Content, h.CheckpointCommit) {
		t.Fatalf("사용자 보드 알림 누락: %+v", inbox.Messages)
	}
	if len(recNotify.list()) == 0 {
		t.Fatal("외부 Notifier 사용자 알림이 전송되지 않음")
	}
}

func TestHandoffTermChangedPreventsLeaseOverwrite(t *testing.T) {
	writeCards(t, finisherCard)
	writeFakeCodexScript(t, `
printf '%s\n' '{"type":"thread.started","thread_id":"th-term"}'
printf '%s\n' '{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":91000},"model_context_window":100000}}}'
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"term 변경 경합 테스트"}}'
`)
	d := newTestDispatcher(t, nil)
	if _, err := d.Board.ClaimCoordinator("codex", 0, time.Hour, "지휘자", []string{"codex", "agy", "finisher"}, false); err != nil {
		t.Fatal(err)
	}
	d.HandoffAcceptor = func(_ context.Context, _ HandoffOffer) (bool, string) {
		// 수신 확인 도중 다른 에이전트가 지휘권을 승계해 term 이 2 로 증가한다
		if _, err := d.Board.ClaimCoordinator("agy", 1, time.Hour, "긴급 승계", []string{"agy", "finisher"}, true); err != nil {
			t.Errorf("강제 승계 실패: %v", err)
		}
		return true, "수락"
	}
	res, err := d.callDelegateCodex(context.Background(), map[string]any{
		"prompt": "이슈 #106 term 변경 테스트", "fallback": []any{"finisher"},
	})
	if err != nil {
		t.Fatal(err)
	}
	task := mustTask(t, d, res.TaskID)
	h := task.Job.Handoff
	if h == nil || h.LeaseHandedOff || h.LeaseError == "" {
		t.Fatalf("term 변경인데 리스 인계가 성공했거나 오류 누락: %+v", h)
	}
	lease, _ := d.Board.GetCoordinator()
	if lease == nil || lease.Leader != "agy" || lease.Term != 2 {
		t.Fatalf("변경된 지휘권이 덮어씌워짐: %+v, want agy@2", lease)
	}
}

func TestHandoffDuplicateSignalsAndLateAckPreventOverwrite(t *testing.T) {
	writeCards(t, `[
		{"id":"cand1","executor":{"type":"command","command":["sh","-c","echo ok"],"prompt_mode":"stdin"}},
		{"id":"cand2","executor":{"type":"command","command":["sh","-c","echo ok"],"prompt_mode":"stdin"}}
	]`)
	d := newTestDispatcher(t, nil)
	if _, err := d.Board.ClaimCoordinator("codex", 0, time.Hour, "지휘자", []string{"codex", "cand1", "cand2"}, false); err != nil {
		t.Fatal(err)
	}
	task, err := d.Board.UpsertTask("user", "codex", "이슈 #106 중복/늦은 확인", "working", "", "th-1")
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.Board.UpdateTaskJob(task.TaskID, &board.TaskJob{
		Agent: "codex", Prompt: "이슈 #106 작업", Cwd: t.TempDir(),
		Resume: board.ResumeSession, Phase: board.JobRunning, MaxAttempts: 3, Fallback: []string{"cand1", "cand2"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 1) 제안 생성 (cand1 에게 offer)
	raw1, err := d.CallTool(context.Background(), "a2a_handoff", map[string]any{
		"action": "initiate", "task_id": task.TaskID, "from_agent": "codex", "trigger_metric": "context", "wait_for_ack": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ho1 := raw1.(map[string]any)["handoff"].(board.HandoffRecord)
	// 2) 중복 임계값 신호 -> 같은 handoff ID 재사용, 중복 제안 없음
	rawDup, err := d.CallTool(context.Background(), "a2a_handoff", map[string]any{
		"action": "initiate", "task_id": task.TaskID, "from_agent": "codex", "trigger_metric": "context", "wait_for_ack": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	hoDup := rawDup.(map[string]any)["handoff"].(board.HandoffRecord)
	if hoDup.ID != ho1.ID || rawDup.(map[string]any)["reused"] != true || len(hoDup.Attempts) != 1 {
		t.Fatalf("중복 신호 차단 실패: %+v", rawDup)
	}
	// 3) cand1 거절 -> cand2 에 재제안
	if _, err := d.CallTool(context.Background(), "a2a_handoff", map[string]any{
		"action": "respond", "task_id": task.TaskID, "handoff_id": ho1.ID, "agent_id": "cand1", "accept": false, "reason": "거절",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CallTool(context.Background(), "a2a_handoff", map[string]any{
		"action": "initiate", "task_id": task.TaskID, "from_agent": "codex", "trigger_metric": "context", "wait_for_ack": true,
	}); err != nil {
		t.Fatal(err)
	}
	// 4) cand1 의 늦은 수락 -> ErrHandoffStale 로 거절되고 지휘권 변경 없음
	if _, err := d.CallTool(context.Background(), "a2a_handoff", map[string]any{
		"action": "respond", "task_id": task.TaskID, "handoff_id": ho1.ID, "agent_id": "cand1", "accept": true, "reason": "늦은 확인",
	}); !errors.Is(err, board.ErrHandoffStale) {
		t.Fatalf("늦은 확인 오류 = %v, want ErrHandoffStale", err)
	}
	// 5) cand2 수락 -> 작업·지휘권 cand2 로 승계(term=2), 이후 cand1 늦은 확인은 ErrHandoffClosed
	if _, err := d.CallTool(context.Background(), "a2a_handoff", map[string]any{
		"action": "respond", "task_id": task.TaskID, "handoff_id": ho1.ID, "agent_id": "cand2", "accept": true, "reason": "인수함",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.CallTool(context.Background(), "a2a_handoff", map[string]any{
		"action": "respond", "task_id": task.TaskID, "handoff_id": ho1.ID, "agent_id": "cand1", "accept": true, "reason": "완료 뒤 늦은 확인",
	}); !errors.Is(err, board.ErrHandoffClosed) {
		t.Fatalf("완료 뒤 늦은 확인 오류 = %v, want ErrHandoffClosed", err)
	}
	lease, _ := d.Board.GetCoordinator()
	gotTask := mustTask(t, d, task.TaskID)
	if lease == nil || lease.Leader != "cand2" || lease.Term != 2 || gotTask.Assignee != "cand2" {
		t.Fatalf("최종 상태 = lease=%+v, assignee=%s, want cand2@2", lease, gotTask.Assignee)
	}
}

func TestHandoffSurvivesSenderSessionTerminationAndCrashRecovery(t *testing.T) {
	t.Run("sender session exits during handoff capture turn", func(t *testing.T) {
		repo := initGitTestRepo(t)
		writeCards(t, finisherCard)
		writeFakeCodexScript(t, `
n=$(cat "$0.count" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$0.count"
if [ "$n" -eq 1 ]; then
  printf 'package app\n// partial edit before crash\n' > app.go
  printf '%s\n' '{"type":"thread.started","thread_id":"th-die"}'
  printf '%s\n' '{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":91000},"model_context_window":100000}}}'
  printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"수정 진행 중"}}'
else
  echo "sender session terminated abruptly" >&2
  exit 1
fi
`)
		d := newTestDispatcher(t, nil)
		res, err := d.callDelegateCodex(context.Background(), map[string]any{
			"prompt": "이슈 #106 송신 세션 종료 테스트", "cwd": repo, "fallback": []any{"finisher"},
		})
		if err != nil {
			t.Fatal(err)
		}
		task := mustTask(t, d, res.TaskID)
		h := task.Job.Handoff
		if task.State != "completed" || task.Job.Agent != "finisher" || h == nil || h.CheckpointCommit == "" {
			t.Fatalf("송신 세션 종료 복구 실패: state=%s agent=%s handoff=%+v", task.State, task.Job.Agent, h)
		}
		if !strings.Contains(strings.Join(h.Unverified, ";"), "송신 세션 종료") {
			t.Fatalf("송신 세션 종료 미확인 기록 누락: %v", h.Unverified)
		}
	})

	t.Run("mid-handoff process crash recovers from saved handoff record", func(t *testing.T) {
		writeCards(t, finisherCard)
		d := newTestDispatcher(t, nil)
		if _, err := d.Board.ClaimCoordinator("codex", 0, time.Hour, "지휘자", []string{"codex", "finisher"}, false); err != nil {
			t.Fatal(err)
		}
		task, err := d.Board.UpsertTask("user", "codex", "이슈 #106 프로세스 중단 복구", "working", "", "")
		if err != nil {
			t.Fatal(err)
		}
		_, err = d.Board.UpdateTaskJob(task.TaskID, &board.TaskJob{
			Agent: "codex", Prompt: "이슈 #106 이어받기", Cwd: t.TempDir(),
			Resume: board.ResumeSession, Phase: board.JobHandingOff, MaxAttempts: 1, Attempts: 1,
			Runner: "dead-runner", RunnerPID: deadPID(t), Fallback: []string{"finisher"},
			Handoff: &board.HandoffRecord{
				ID: "ho-crash-1", TaskID: task.TaskID, FromAgent: "codex", Status: board.HandoffPreparing,
				TriggerMetric: "context", TriggerReason: "context remaining 10%", Issue: "#106",
				Completed: "초안 저장", Remaining: "마무리", NoteCaptured: true,
				WasCoordinator: true, ExpectedTerm: 1,
			},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		rep, err := d.RecoverJobs()
		if err != nil || len(rep.Resumed) != 1 {
			t.Fatalf("RecoverJobs = %+v (%v)", rep, err)
		}
		d.Wait()
		got := mustTask(t, d, task.TaskID)
		lease, _ := d.Board.GetCoordinator()
		if got.State != "completed" || got.Job.Agent != "finisher" || lease == nil || lease.Leader != "finisher" || lease.Term != 2 {
			t.Fatalf("중단 복구 결과 = state=%s agent=%s lease=%+v", got.State, got.Job.Agent, lease)
		}
	})
}
