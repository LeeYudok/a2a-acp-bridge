package dispatch

import (
	"context"
	"fmt"
	"strings"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/claude"
)

// fallbackReplyLimit 는 넘길 때 전하는 이전 에이전트 마지막 응답의 최대 길이(글자)다
const fallbackReplyLimit = 2000

// failOver 는 지금 에이전트가 작업을 끝내지 못했을 때 남은 대체 에이전트 중 첫 실행 가능한 쪽으로 넘긴다(#68).
// 같은 작업 ID·작업 폴더에서 시도 횟수를 새로 세고, 새 세션으로 시작한다. 넘겼으면 true.
func (d *Dispatcher) failOver(r *jobRun, reason, lastReply string) bool {
	job, err := d.jobSnapshot(r.t.taskID)
	if err != nil {
		return false
	}
	job.ReadOnly = readOnlyJob(job) // 모드를 지우기 전에 읽기 전용 여부를 고정한다
	job.Mode, job.Model = "", ""    // ACP 모드·모델은 이전 실행기 것이라 넘기지 않는다
	var deferred []string
	for len(job.Fallback) > 0 {
		next := job.Fallback[0]
		job.Fallback = job.Fallback[1:]
		if d.Board.CooldownUntil(next) > 0 {
			deferred = append(deferred, next)
			reason += fmt.Sprintf("; %s 사용량 한도 대기 중", next)
			continue
		}
		backend, mode, berr := d.backendFor(next, job)
		if berr != nil {
			reason += fmt.Sprintf("; %s 실행 불가(%v)", next, berr)
			continue
		}
		var nextSession string
		if _, ok := backend.(claudeBackend); ok {
			nextSession, berr = claude.NewSessionID()
			if berr != nil {
				reason += fmt.Sprintf("; %s 세션 ID 생성 불가(%v)", next, berr)
				continue
			}
		}
		remaining := append(append([]string{}, job.Fallback...), deferred...)
		prev := r.agentID
		_, uerr := d.Board.UpdateOwnedJob(r.t.taskID, runnerID, func(t *board.Task) error {
			t.Assignee, t.SessionRef = next, nextSession
			t.Job.Agent, t.Job.Fallback = next, remaining
			t.Job.Attempts, t.Job.VerifyRuns, t.Job.Phase = 0, 0, board.JobRunning
			t.Job.Settlement = nil
			t.Job.Mode, t.Job.Model, t.Job.SessionName, t.Job.ReadOnly = "", "", "", job.ReadOnly
			if _, isACP := backend.(acpBackend); isACP {
				t.Job.Mode = mode
			}
			t.Job.Handoffs = append(t.Job.Handoffs, prev+"→"+next+": "+reason)
			t.Job.LastError = "넘김: " + prev + "→" + next + ": " + reason
			t.State = "working"
			return nil
		})
		if uerr != nil {
			return false
		}
		r.agentID, r.backend = next, backend
		r.configureSessionPool()
		r.t.sid, r.t.sessionName, r.t.mode, r.t.model = nextSession, "", mode, ""
		r.t.newSession = nextSession != ""
		r.prompt = fallbackPrompt(r.t.prompt, prev, reason, lastReply)
		r.strict, r.verifyFirst, r.switched = false, false, true
		return true
	}
	return false
}

func fallbackPrompt(original, prev, reason, lastReply string) string {
	if runes := []rune(lastReply); len(runes) > fallbackReplyLimit {
		lastReply = "…" + string(runes[len(runes)-fallbackReplyLimit:])
	}
	var b strings.Builder
	fmt.Fprintf(&b, "다른 에이전트(%s)가 이 작업을 끝내지 못해 넘겨받았다. 사유: %s\n", prev, reason)
	b.WriteString("작업 폴더의 현재 상태를 먼저 확인하고, 이미 된 부분은 반복하지 말고 남은 작업을 끝내라.\n")
	if strings.TrimSpace(lastReply) != "" {
		fmt.Fprintf(&b, "\n이전 에이전트의 마지막 응답:\n\n%s\n", lastReply)
	}
	fmt.Fprintf(&b, "\n원래 요청:\n\n%s", original)
	return b.String()
}

// recoverByFallback 은 재시작 뒤 이어 갈 수 없는 작업을 대체 에이전트로 넘겨 백그라운드에서 다시 돌린다
func (d *Dispatcher) recoverByFallback(t board.Task, reason string) bool {
	j := t.Job
	if len(j.Fallback) == 0 || j.Resume != board.ResumeSession {
		return false
	}
	r := jobRun{
		agentID: j.Agent, prompt: j.Prompt,
		t: agyTurn{from: t.Creator, cwd: j.Cwd, prompt: j.Prompt, taskID: t.TaskID, mode: j.Mode, model: j.Model},
	}
	if !d.failOver(&r, reason, "") {
		return false
	}
	d.goAsyncJob(t.TaskID, func(ctx context.Context) { _, _ = d.runJob(ctx, r) })
	return true
}

// modeIf 는 대체 에이전트가 끝냈을 때 원래 실행기의 모드를 결과에 남기지 않게 한다
func modeIf(same bool, mode string) string {
	if same {
		return mode
	}
	return ""
}

// earliestCandidateCooldown 은 주어진 후보 에이전트 중 가장 빨리 풀리는 쿨다운 시각(Unix 초)을 돌려준다.
func (d *Dispatcher) earliestCandidateCooldown(primary string, fallback []string) float64 {
	var earliest float64
	check := func(id string) {
		if id == "" {
			return
		}
		if c := d.Board.CooldownUntil(id); c > 0 && (earliest == 0 || c < earliest) {
			earliest = c
		}
	}
	check(primary)
	for _, id := range fallback {
		check(id)
	}
	return earliest
}
