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

func TestAutoReviewGroupDispatchesTwoReviewersAndRecordsBoth(t *testing.T) {
	d, repo, base := worktreeFixture(t)
	writeCards(t, `[
		{"id":"rev-a","executor":{"type":"command","command":["sh","-c","cat >/dev/null; printf 'EVIDENCE: main.go:10 ok (%s)\nLGTM\n' \"$(git rev-parse HEAD)\""],"prompt_mode":"stdin"}},
		{"id":"rev-b","executor":{"type":"command","command":["sh","-c","cat >/dev/null; printf 'EVIDENCE: test.go:20 ok (%s)\nLGTM\n' \"$(git rev-parse HEAD)\""],"prompt_mode":"stdin"}}
	]`)
	writeJobsOffContract(t, `{"review_agents":["rev-a","rev-b"]}`)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, err := d.CallTool(ctx, "a2a_delegate_to_agent", map[string]any{
		"agent_id": "rev-a", "sandbox": "read-only", "cwd": repo, "worktree_base": base, "prompt": "커밋 리뷰해라",
	})
	if err != nil {
		t.Fatalf("자동 리뷰 그룹 위임 실패: %v", err)
	}
	res := raw.(CommandDelegateResult)
	if res.GroupID == "" || res.ReviewGroup == nil {
		t.Fatalf("자동 리뷰 그룹이 생성되지 않음: %+v", res)
	}
	if res.ReviewGroup.Quorum != 2 || res.ReviewGroup.Succeeded != 2 || !res.ReviewGroup.QuorumMet || res.ReviewGroup.Diverged {
		t.Fatalf("ReviewGroup 요약 불일치: %+v", res.ReviewGroup)
	}
	statusRaw, err := d.CallTool(ctx, "a2a_group_status", map[string]any{"group_id": res.GroupID})
	if err != nil {
		t.Fatalf("그룹 조회 실패: %v", err)
	}
	got := statusRaw.(GroupResult)
	if got.Group.BaseCommit != base || len(got.Group.Members) != 2 || len(got.Tasks) != 2 {
		t.Fatalf("그룹 기록 = %+v, 원하는 커밋 %s", got, base)
	}
	if got.Group.Members[0].Agent != "rev-a" || got.Group.Members[1].Agent != "rev-b" ||
		got.Group.Members[0].TaskID == got.Group.Members[1].TaskID {
		t.Fatalf("리뷰어 두 명의 태스크가 구분되어 기록되지 않음: %+v", got.Group.Members)
	}
	for _, task := range got.Tasks {
		if task.GroupID != res.GroupID || task.Worktree == nil || task.Worktree.BaseCommit != base {
			t.Fatalf("리뷰 태스크가 같은 커밋·그룹에 연결되지 않음: %+v", task)
		}
	}
}

func TestAutoReviewGroupEscalatesDivergenceWithEvidence(t *testing.T) {
	d, repo, _ := worktreeFixture(t)
	writeCards(t, `[
		{"id":"rev-ok","executor":{"type":"command","command":["sh","-c","cat >/dev/null; printf 'EVIDENCE: main.go:10 정상 동작 확인\nLGTM\n'"],"prompt_mode":"stdin"}},
		{"id":"rev-bad","executor":{"type":"command","command":["sh","-c","cat >/dev/null; printf 'EVIDENCE: auth.go:42 권한 검사 누락\n수정 필요: 인가 검증 추가\n'"],"prompt_mode":"stdin"}}
	]`)
	writeJobsOffContract(t, `{"review_agents":["rev-ok","rev-bad"]}`)

	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{
		"agent_id": "rev-ok", "sandbox": "read-only", "cwd": repo, "prompt": "교차 리뷰",
	})
	if err != nil {
		t.Fatalf("리뷰 그룹 실행 실패: %v", err)
	}
	res := raw.(CommandDelegateResult)
	if res.ReviewGroup == nil || !res.ReviewGroup.Diverged {
		t.Fatalf("결과 불일치를 감지하지 못함: %+v", res.ReviewGroup)
	}
	for _, want := range []string{"리뷰 결과 불일치", "main.go:10 정상 동작 확인", "auth.go:42 권한 검사 누락"} {
		if !strings.Contains(res.ReviewGroup.Escalation, want) || !strings.Contains(res.BoardWarning, want) {
			t.Fatalf("에스컬레이션에 %q 누락: escalation=%q warn=%q", want, res.ReviewGroup.Escalation, res.BoardWarning)
		}
	}
}

func TestAutoReviewGroupShortfallWarnsAndQuorumOneOptsOut(t *testing.T) {
	d, repo, _ := worktreeFixture(t)
	writeCards(t, `[
		{"id":"rev-only","executor":{"type":"command","command":["sh","-c","cat >/dev/null; printf 'EVIDENCE: a.go:1 ok\nLGTM\n'"],"prompt_mode":"stdin"}},
		{"id":"rev-down","availability":"unavailable","executor":{"type":"command","command":["sh","-c","exit 1"],"prompt_mode":"stdin"}}
	]`)
	writeJobsOffContract(t, `{"review_agents":["rev-only","rev-down"]}`)

	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{
		"agent_id": "rev-only", "sandbox": "read-only", "cwd": repo, "prompt": "단독 폴백 확인",
	})
	if err != nil {
		t.Fatalf("단독 리뷰 실패: %v", err)
	}
	res := raw.(CommandDelegateResult)
	if res.GroupID != "" || !strings.Contains(res.BoardWarning, "리뷰 quorum(2) 미달") || !strings.Contains(res.BoardWarning, "현재 여유 슬롯") {
		t.Fatalf("quorum 미달 경고 누락: group=%q warn=%q", res.GroupID, res.BoardWarning)
	}

	rawOptOut, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", map[string]any{
		"agent_id": "rev-only", "sandbox": "read-only", "cwd": repo, "prompt": "단독 허용", "review_quorum": float64(1),
	})
	if err != nil {
		t.Fatalf("quorum=1 위임 실패: %v", err)
	}
	if res2 := rawOptOut.(CommandDelegateResult); res2.GroupID != "" || res2.BoardWarning != "" {
		t.Fatalf("review_quorum=1 인데 그룹/경고가 생김: %+v", res2)
	}
}

func TestGroupQuorumMissedReportsWarning(t *testing.T) {
	d, repo, base := worktreeFixture(t)
	writeCards(t, `[
		{"id":"ok","executor":{"type":"command","command":["sh","-c","cat >/dev/null; printf 'EVIDENCE: ok:1\nLGTM\n'"],"prompt_mode":"stdin"}},
		{"id":"boom","executor":{"type":"command","command":["sh","-c","exit 9"],"prompt_mode":"stdin"}}
	]`)
	raw, err := d.CallTool(context.Background(), "a2a_delegate_group", map[string]any{
		"agents": []any{"ok", "boom"}, "cwd": repo, "worktree_base": base, "prompt": "그룹 리뷰",
	})
	if err != nil {
		t.Fatalf("a2a_delegate_group 실패: %v", err)
	}
	got := raw.(GroupResult)
	if got.Quorum != 2 || got.Succeeded != 1 || got.Failed != 1 || got.QuorumMet ||
		!strings.Contains(got.Warning, "그룹 quorum 미달") || !strings.Contains(got.Warning, "현재 여유 슬롯") {
		t.Fatalf("그룹 quorum 미달 결과 불일치: %+v", got)
	}
}

func TestJudgeQuorumRunsTwoJudgesAndEscalatesDivergence(t *testing.T) {
	writeFakeCodex := func(t *testing.T, msg string) {
		t.Helper()
		script := filepath.Join(t.TempDir(), "fake-codex-judge")
		body := "#!/bin/sh\nprintf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"th-j\"}'\n" +
			"printf '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"%s\"}}\\n' '" + msg + "'\n"
		if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("A2A_CODEX_COMMAND", script)
		t.Setenv("A2A_CODEX_AGENT_ID", "")
	}

	t.Run("unanimous done records both judges", func(t *testing.T) {
		writeJobsOffContract(t, `{"judge_agents":["claude","codex"]}`)
		judgeLog(t)
		claudeJudge(t, `printf '{"type":"result","is_error":false,"result":"EVIDENCE: claude checked file.go:5\\nVERDICT: DONE","session_id":"s-j1"}'`)
		writeFakeCodex(t, `EVIDENCE: codex checked test.go:9\nVERDICT: DONE`)
		d := newTestDispatcher(t, newMockPool(t))
		task := delegateAgy(t, d, map[string]any{"prompt": "구현해"})
		if task.State != "completed" || task.Job.Verdict != "claude+codex: DONE" ||
			!strings.Contains(task.Job.VerdictEvidence, "claude checked file.go:5") ||
			!strings.Contains(task.Job.VerdictEvidence, "codex checked test.go:9") {
			t.Fatalf("2인 만장일치 판정 = %s/%q/%q", task.State, task.Job.Verdict, task.Job.VerdictEvidence)
		}
	})

	t.Run("diverged verdicts escalate with both evidences", func(t *testing.T) {
		writeJobsOffContract(t, `{"judge_agents":["claude","codex"]}`)
		judgeLog(t)
		claudeJudge(t, `printf '{"type":"result","is_error":false,"result":"EVIDENCE: claude checked ok.go:1\\nVERDICT: DONE","session_id":"s-j2"}'`)
		writeFakeCodex(t, `EVIDENCE: codex found bug.go:77\nVERDICT: CONTINUE: 에러 처리 누락`)
		d := newTestDispatcher(t, newMockPool(t))
		task := delegateAgy(t, d, map[string]any{"prompt": "구현해"})
		if task.State != "input-required" || task.Job.Phase != board.JobInterrupted ||
			task.Job.Verdict != "claude+codex: DIVERGED" {
			t.Fatalf("불일치 판정 상태 = %s/%s/%q", task.State, task.Job.Phase, task.Job.Verdict)
		}
		for _, want := range []string{"판정자 결과 불일치", "claude checked ok.go:1", "codex found bug.go:77"} {
			if !strings.Contains(task.Job.VerdictEvidence, want) {
				t.Fatalf("불일치 근거에 %q 누락: %q", want, task.Job.VerdictEvidence)
			}
		}
	})
}

func TestJobsConfigValidatesReviewQuorumAndParallelSplit(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	for _, cfg := range []string{
		`{"review_quorum":0}`,
		`{"review_quorum":17}`,
		`{"parallel_split":"invalid"}`,
	} {
		writeJobsOffContract(t, cfg)
		if _, err := d.CallTool(context.Background(), "acp_delegate_to_agy", map[string]any{"prompt": "단순 작업"}); err == nil || !strings.Contains(err.Error(), "jobs.json") {
			t.Fatalf("잘못된 설정 %s 가 통과됨: %v", cfg, err)
		}
	}
}
