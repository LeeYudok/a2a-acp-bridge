package dispatch

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

const quotaCards = `[
	{"id":"limited","executor":{"type":"command","command":["sh","-c","cat >/dev/null; echo '429 Too Many Requests: usage limit reached' >&2; exit 1"],"prompt_mode":"stdin"}},
	{"id":"finisher","executor":{"type":"command","command":["sh","-c","cat >/dev/null; echo 끝냄"],"prompt_mode":"stdin"}},
	{"id":"finisher2","executor":{"type":"command","command":["sh","-c","cat >/dev/null; echo 두번째가 끝냄"],"prompt_mode":"stdin"}}
]`

func delegateCard(t *testing.T, d *Dispatcher, args map[string]any) board.Task {
	t.Helper()
	raw, err := d.CallTool(context.Background(), "a2a_delegate_to_agent", args)
	if err != nil && !strings.Contains(err.Error(), "limit") {
		t.Fatalf("위임 실패: %v", err)
	}
	d.Wait()
	return mustTask(t, d, raw.(CommandDelegateResult).TaskID)
}

func TestQuotaErrorHandsOffWithoutBurningAttempts(t *testing.T) {
	writeCards(t, quotaCards)
	d := newTestDispatcher(t, nil)
	task := delegateCard(t, d, map[string]any{"agent_id": "limited", "prompt": "일", "fallback": []any{"finisher"}})
	if task.State != "completed" || task.Job.Agent != "finisher" || len(task.Job.Handoffs) != 1 ||
		!strings.Contains(task.Job.Handoffs[0], "사용량 한도") {
		t.Fatalf("한도 넘김 = %s/%s/%v", task.State, task.Job.Agent, task.Job.Handoffs)
	}
	if d.Board.CooldownUntil("limited") == 0 {
		t.Fatal("한도에 걸린 에이전트가 쉬는 상태로 기록되지 않음")
	}
}

func TestFallbackSkipsAgentsInCooldown(t *testing.T) {
	writeCards(t, quotaCards)
	d := newTestDispatcher(t, nil)
	_ = d.Board.SetCooldown("finisher", float64(time.Now().Add(time.Hour).Unix()))
	task := delegateCard(t, d, map[string]any{"agent_id": "limited", "prompt": "일", "fallback": []any{"finisher", "finisher2"}})
	if task.State != "completed" || task.Job.Agent != "finisher2" {
		t.Fatalf("쉬는 에이전트 건너뛰기 = %s/%s/%v", task.State, task.Job.Agent, task.Job.Handoffs)
	}
}

func TestQuotaWithoutFallbackSuspendsUntilCooldownEnds(t *testing.T) {
	writeCards(t, quotaCards)
	d := newTestDispatcher(t, nil)
	task := delegateCard(t, d, map[string]any{"agent_id": "limited", "prompt": "일", "fallback": "none", "async": true})
	if task.State != "working" || task.Job.Phase != board.JobSuspended || task.Job.NotBefore == 0 || task.Job.Attempts != 0 || task.Job.Runner != "" {
		t.Fatalf("한도 보류 = %s/%s/not_before %v/attempts %d/runner %q", task.State, task.Job.Phase, task.Job.NotBefore, task.Job.Attempts, task.Job.Runner)
	}
	if rep, _ := d.RecoverJobs(); len(rep.Resumed)+len(rep.Interrupted) != 0 {
		t.Fatalf("한도가 풀리기 전에 넘겨받음: %+v", rep)
	}
	// 한도가 풀리면 세션이 없어도 원래 요청으로 새로 시작한다(이번엔 다시 한도 → 보류 2회째)
	_, _ = d.Board.UpdateTaskJob(task.TaskID, nil, func(t *board.Task) error { t.Job.NotBefore = 1; return nil })
	if rep, _ := d.RecoverJobs(); len(rep.Resumed) != 1 {
		t.Fatalf("한도가 풀린 뒤 재개하지 않음: %+v", rep)
	}
	d.Wait()
	if got := mustTask(t, d, task.TaskID); got.State != "working" || got.Job.QuotaWaits != 2 {
		t.Fatalf("재개 뒤 = %s/quota_waits %d", got.State, got.Job.QuotaWaits)
	}
}

func TestQuotaWaitsAreCapped(t *testing.T) {
	writeCards(t, quotaCards)
	d := newTestDispatcher(t, nil)
	task := delegateCard(t, d, map[string]any{"agent_id": "limited", "prompt": "일", "fallback": "none", "async": true})
	_, _ = d.Board.UpdateTaskJob(task.TaskID, nil, func(t *board.Task) error {
		t.Job.NotBefore, t.Job.QuotaWaits = 1, maxQuotaWaits
		return nil
	})
	if rep, _ := d.RecoverJobs(); len(rep.Resumed) != 1 {
		t.Fatalf("재개하지 않음: %+v", rep)
	}
	d.Wait()
	if got := mustTask(t, d, task.TaskID); got.State != "input-required" || !strings.Contains(got.Job.LastError, "한도 보류") {
		t.Fatalf("상한 뒤 = %s/%q", got.State, got.Job.LastError)
	}
}

func TestFallbackNoneAsArrayDisablesChain(t *testing.T) {
	writeCards(t, quotaCards)
	writeJobsOffContract(t, `{"default_fallback":["finisher"]}`)
	d := newTestDispatcher(t, nil)
	task := delegateCard(t, d, map[string]any{"agent_id": "limited", "prompt": "일", "fallback": []any{"none"}, "async": true})
	if len(task.Job.Fallback) != 0 || task.Job.Agent != "limited" {
		t.Fatalf("[\"none\"] = %v/%s", task.Job.Fallback, task.Job.Agent)
	}
}

func TestQuotaPattern(t *testing.T) {
	for msg, want := range map[string]bool{
		"HTTP 429": true, "Rate limit exceeded": true, "You exceeded your current quota": true,
		"usage limit reached, try again at 5pm": true, "exit status 1": false, "context length 4290 tokens": false,
	} {
		if got := isQuotaError(errString(msg)); got != want {
			t.Fatalf("isQuotaError(%q) = %v, 원하는 값 %v", msg, got, want)
		}
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func TestStartJobReroutesCooledDownAgent(t *testing.T) {
	writeCards(t, quotaCards)
	writeJobsOffContract(t, `{}`)
	d := newTestDispatcher(t, nil)
	if err := d.Board.SetCooldown("limited", float64(time.Now().Add(10*time.Minute).UnixNano())/1e9); err != nil {
		t.Fatal(err)
	}
	task := delegateCard(t, d, map[string]any{"agent_id": "limited", "prompt": "일", "fallback": "finisher"})
	if task.State != "completed" || task.Assignee != "finisher" {
		t.Fatalf("쿨다운 우회 = %s/%s, want completed/finisher", task.State, task.Assignee)
	}
	if len(task.Job.Handoffs) != 1 || !strings.HasPrefix(task.Job.Handoffs[0], "limited→finisher:") {
		t.Fatalf("handoffs = %+v", task.Job.Handoffs)
	}
}
