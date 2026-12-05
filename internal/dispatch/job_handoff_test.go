package dispatch

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// claimTestCoordinator 는 테스트의 참여 에이전트를 모두 승계 적격으로 등록해 지휘권을 claim 한다(#105).
// 실제 claim 은 승계 규칙(등록·가용·지휘 가능)을 통과한 후보만 허용하므로 테스트에서 적격 맵을 만든다.
func claimTestCoordinator(t *testing.T, b *board.Board, agentID string, expectedTerm uint64, activeAgents []string) board.CoordinatorLease {
	t.Helper()
	eligible := make(map[string]board.AgentEligibility, len(activeAgents))
	for _, id := range activeAgents {
		eligible[id] = board.AgentEligibility{Registered: true, Available: true, CoordinatorCapable: true}
	}
	lease, err := b.ClaimCoordinator(agentID, expectedTerm, time.Hour, "테스트 지휘자", activeAgents, false, eligible, activeAgents)
	if err != nil {
		t.Fatalf("지휘권 claim 실패(%s@%d): %v", agentID, expectedTerm, err)
	}
	return lease
}

func writeFakeCodexScript(t *testing.T, body string) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "fake-codex")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_CODEX_COMMAND", script)
	t.Setenv("A2A_CODEX_AGENT_ID", "")
	t.Setenv("A2A_CODEX_HOME", t.TempDir())
	return script
}

func initGitTestRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init")
	if err := os.WriteFile(filepath.Join(repo, "app.go"), []byte("package app\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "app.go")
	run("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "init")
	return repo
}

func TestPreemptiveHandoffOnContextThresholdOnly(t *testing.T) {
	writeCards(t, finisherCard)
	writeFakeCodexScript(t, `
printf '%s\n' '{"type":"thread.started","thread_id":"th-ctx"}'
printf '%s\n' '{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":85000},"model_context_window":100000}}}'
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"부분 완료\nEVIDENCE: app.go:1"}}'
`)
	d := newTestDispatcher(t, nil)
	res, err := d.callDelegateCodex(context.Background(), map[string]any{
		"prompt": "이슈 #106 컨텍스트 임계값 테스트", "fallback": []any{"finisher"},
	})
	if err != nil {
		t.Fatalf("위임 실패: %v", err)
	}
	task := mustTask(t, d, res.TaskID)
	if task.State != "completed" || task.Job.Agent != "finisher" || task.Job.Handoff == nil {
		t.Fatalf("사전 인계 결과 = state=%s agent=%s handoff=%+v", task.State, task.Job.Agent, task.Job.Handoff)
	}
	h := task.Job.Handoff
	if h.TriggerMetric != "context" || h.Status != board.HandoffCompleted || h.TaskID != res.TaskID {
		t.Fatalf("handoff = %+v", h)
	}
	if h.Usage == nil || h.Usage.ContextStatus != board.MetricKnown || h.Usage.AccountStatus != board.MetricUnknown {
		t.Fatalf("usage = %+v, want context=known account=unknown", h.Usage)
	}
}

func TestPreemptiveHandoffOnAccountThresholdSkipsSharedQuota(t *testing.T) {
	writeCards(t, `[
		{"id":"codex-peer","family":"codex","quota_group":"codex","executor":{"type":"command","command":["sh","-c","cat >/dev/null; echo SHOULD_NOT_RUN; exit 9"],"prompt_mode":"stdin"}},
		{"id":"finisher","family":"other","executor":{"type":"command","command":["sh","-c","cat >/dev/null; printf '다른 한도에서 완료\\nDOK3_DONE\\n'"],"prompt_mode":"stdin"}}
	]`)
	writeFakeCodexScript(t, `
printf '%s\n' '{"type":"thread.started","thread_id":"th-acc"}'
printf '%s\n' '{"type":"event_msg","payload":{"type":"token_count","rate_limits":{"primary":{"used_percent":90,"resets_at":1999999999}}}}'
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"계정 한도 임박"}}'
`)
	d := newTestDispatcher(t, nil)
	res, err := d.callDelegateCodex(context.Background(), map[string]any{
		"prompt": "이슈 #106 계정 한도 테스트", "fallback": []any{"codex-peer", "finisher"},
	})
	if err != nil {
		t.Fatalf("위임 실패: %v", err)
	}
	task := mustTask(t, d, res.TaskID)
	if task.State != "completed" || task.Job.Agent != "finisher" || task.Job.Handoff == nil {
		t.Fatalf("결과 = state=%s agent=%s handoff=%+v", task.State, task.Job.Agent, task.Job.Handoff)
	}
	h := task.Job.Handoff
	if h.TriggerMetric != "account" || h.Usage.ContextStatus != board.MetricUnknown || h.Usage.AccountStatus != board.MetricKnown {
		t.Fatalf("handoff metric/usage = %s / %+v", h.TriggerMetric, h.Usage)
	}
	if !strings.Contains(strings.Join(h.SkippedCandidates, ";"), "codex-peer: 같은 한도 공유") {
		t.Fatalf("같은 한도 후보 건너뛰기 누락: %v", h.SkippedCandidates)
	}
	if d.Board.CooldownUntil("codex") == 0 {
		t.Fatal("계정 임계값 도달 뒤 codex 쿨다운이 기록되지 않음")
	}
}

func TestPreemptiveHandoffCreatesCheckpointAndRestoresUncommittedChanges(t *testing.T) {
	repo := initGitTestRepo(t)
	promptLog := filepath.Join(t.TempDir(), "receiver-prompt.txt")
	writeCards(t, `[{"id":"finisher","executor":{"type":"command","command":["sh","-c","cat > '`+promptLog+`'; printf '체크포인트 이어받아 끝냄\\nDOK3_DONE\\n'"],"prompt_mode":"stdin"}}]`)
	writeFakeCodexScript(t, `
n=$(cat "$0.count" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$0.count"
if [ "$n" -eq 1 ]; then
  printf 'package app\n// uncommitted work\n' > app.go
  printf '%s\n' '{"type":"thread.started","thread_id":"th-ckpt"}'
  printf '%s\n' '{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":88000},"model_context_window":100000}}}'
  printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"app.go 수정 중 PR #999\nEVIDENCE: app.go:2"}}'
else
  printf '%s\n' '{"type":"thread.started","thread_id":"th-ckpt"}'
  printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"완료: app.go 초안 작성\n남은 일: 테스트 작성\nPR: PR #999\n검증: 미실행\n다음 명령: go test ./...\nEVIDENCE: app.go:2\nUNVERIFIED: 전체 테스트 미실행"}}'
fi
`)
	d := newTestDispatcher(t, nil)
	res, err := d.callDelegateCodex(context.Background(), map[string]any{
		"prompt": "이슈 #106 체크포인트 인계 테스트", "cwd": repo, "fallback": []any{"finisher"},
	})
	if err != nil {
		t.Fatalf("위임 실패: %v", err)
	}
	task := mustTask(t, d, res.TaskID)
	h := task.Job.Handoff
	if h == nil || h.CheckpointCommit == "" || h.Branch == "" || h.Commit == "" || h.Issue != "#106" || h.PR != "PR #999" {
		t.Fatalf("구조화 인계 기록 누락: %+v", h)
	}
	if h.Completed != "app.go 초안 작성" || h.Remaining != "테스트 작성" || h.NextCommand != "go test ./..." {
		t.Fatalf("요약 병합 실패: %+v", h)
	}
	recvPrompt, _ := os.ReadFile(promptLog)
	if !strings.Contains(string(recvPrompt), res.TaskID) || !strings.Contains(string(recvPrompt), h.CheckpointCommit) {
		t.Fatalf("수신자 프롬프트에 작업 ID/체크포인트 누락:\n%s", recvPrompt)
	}
	// 저장된 체크포인트로 새 워크트리를 복원해 미커밋 변경이 보존됐는지 확인한다
	restoredRaw, err := d.CallTool(context.Background(), "a2a_restore_checkpoint", map[string]any{
		"task_id": res.TaskID, "commit": h.CheckpointCommit,
	})
	if err != nil {
		t.Fatalf("체크포인트 복원 실패: %v", err)
	}
	restored := restoredRaw.(board.Task)
	gotFile, err := os.ReadFile(filepath.Join(restored.Worktree.Path, "app.go"))
	if err != nil || !strings.Contains(string(gotFile), "uncommitted work") {
		t.Fatalf("복원 파일 내용 = %q (%v)", gotFile, err)
	}
}

func TestUnknownUsageSessionFallsBackToQuotaErrorRecovery(t *testing.T) {
	writeCards(t, finisherCard)
	script := filepath.Join(t.TempDir(), "fake-claude")
	body := `#!/bin/sh
n=$(cat "$0.count" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$0.count"
if [ "$n" -eq 1 ]; then
  printf '%s\n' '{"type":"result","is_error":false,"result":"아직 작업 중","session_id":"cl-1"}'
else
  echo '429 Too Many Requests: usage limit reached' >&2
  exit 1
fi
`
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("A2A_CLAUDE_COMMAND", script)
	d := newTestDispatcher(t, nil)
	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_claude", map[string]any{
		"prompt": "사용량 미확인 세션", "permission_mode": "acceptEdits", "max_attempts": 3.0, "fallback": []any{"finisher"},
	})
	if err != nil {
		t.Fatalf("위임 실패: %v", err)
	}
	task := mustTask(t, d, raw.(ClaudeDelegateResult).TaskID)
	if task.State != "completed" || task.Job.Agent != "finisher" {
		t.Fatalf("기존 한도 오류 복구 실패: %s/%s", task.State, task.Job.Agent)
	}
	if task.Job.Handoff != nil {
		t.Fatalf("사용량 미확인 세션에서 임계값 인계가 발동함: %+v", task.Job.Handoff)
	}
	if task.Job.Usage == nil || task.Job.Usage.ContextStatus != board.MetricUnknown || task.Job.Usage.AccountStatus != board.MetricUnknown {
		t.Fatalf("Claude 사용량 상태 = %+v, want unknown/unknown", task.Job.Usage)
	}
	if len(task.Job.Handoffs) != 1 || !strings.Contains(task.Job.Handoffs[0], "사용량 한도") {
		t.Fatalf("기존 오류 복구 이력 = %v", task.Job.Handoffs)
	}
}

func TestCoordinatorVsWorkerHandoffPaths(t *testing.T) {
	t.Run("coordinator hands off lease and notifies participants", func(t *testing.T) {
		writeCards(t, `[{"id":"finisher","coordinator_capable":true,"executor":{"type":"command","command":["sh","-c","cat >/dev/null; printf '지휘자 인계 완료\\nDOK3_DONE\\n'"],"prompt_mode":"stdin"}}]`)
		writeFakeCodexScript(t, `
printf '%s\n' '{"type":"thread.started","thread_id":"th-coord"}'
printf '%s\n' '{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":90000},"model_context_window":100000}}}'
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"지휘자 작업 진행 중"}}'
`)
		d := newTestDispatcher(t, nil)
		claimTestCoordinator(t, d.Board, "codex", 0, []string{"codex", "agy", "finisher"})
		res, err := d.callDelegateCodex(context.Background(), map[string]any{
			"prompt": "이슈 #106 지휘자 인계", "fallback": []any{"finisher"},
		})
		if err != nil {
			t.Fatal(err)
		}
		task := mustTask(t, d, res.TaskID)
		h := task.Job.Handoff
		if h == nil || !h.WasCoordinator || h.ExpectedTerm != 1 || !h.LeaseHandedOff || h.ConfirmedLeader != "finisher" || h.ConfirmedTerm != 2 {
			t.Fatalf("지휘권 인계 결과 = %+v", h)
		}
		lease, err := d.Board.GetCoordinator()
		if err != nil || lease == nil || lease.Leader != "finisher" || lease.Term != 2 {
			t.Fatalf("coord status = %+v (%v), want finisher@2", lease, err)
		}
		inbox, err := d.Board.ReceiveInbox("agy", false, false, 20, false)
		if err != nil || len(inbox.Messages) == 0 || !strings.Contains(inbox.Messages[len(inbox.Messages)-1].Content, "지휘권 인계 완료") {
			t.Fatalf("참여 에이전트 공지 누락: %+v (%v)", inbox, err)
		}
	})

	t.Run("worker handoff keeps coordinator lease unchanged", func(t *testing.T) {
		writeCards(t, finisherCard)
		writeFakeCodexScript(t, `
printf '%s\n' '{"type":"thread.started","thread_id":"th-worker"}'
printf '%s\n' '{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"total_tokens":90000},"model_context_window":100000}}}'
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"일반 작업자 진행 중"}}'
`)
		d := newTestDispatcher(t, nil)
		claimTestCoordinator(t, d.Board, "agy", 0, []string{"agy", "codex", "finisher"})
		res, err := d.callDelegateCodex(context.Background(), map[string]any{
			"prompt": "이슈 #106 일반 작업자 인계", "fallback": []any{"finisher"},
		})
		if err != nil {
			t.Fatal(err)
		}
		task := mustTask(t, d, res.TaskID)
		if task.State != "completed" || task.Job.Agent != "finisher" || task.Job.Handoff == nil || task.Job.Handoff.WasCoordinator {
			t.Fatalf("일반 작업자 인계 = state=%s agent=%s handoff=%+v", task.State, task.Job.Agent, task.Job.Handoff)
		}
		lease, err := d.Board.GetCoordinator()
		if err != nil || lease == nil || lease.Leader != "agy" || lease.Term != 1 {
			t.Fatalf("일반 작업자 인계에서 지휘권이 변경됨: %+v (%v)", lease, err)
		}
	})
}
