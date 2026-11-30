package dispatch

import (
	"fmt"
	"regexp"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// quotaCooldown 은 사용량 한도에 걸린 에이전트를 쉬게 하는 시간이다(#82)
var quotaCooldown = 30 * time.Minute

// quotaPattern 은 실행기 오류 중 사용량·요청 한도를 뜻하는 문구다
var quotaPattern = regexp.MustCompile(`(?i)\b429\b|rate[ _-]?limit|quota|usage limit|too many requests|insufficient[ _]credit|credit balance|resource[ _]exhausted|limit (?:reached|exceeded)`)

func isQuotaError(err error) bool {
	return err != nil && quotaPattern.MatchString(err.Error())
}

// handleQuota 는 사용량 한도 오류를 처리한다. 시도를 쓰지 않고 에이전트를 쉬게 한 뒤 대체 에이전트로 넘기고,
// 넘길 곳이 없으면 한도가 풀릴 때까지 보류해 복구 감시가 다시 잇게 한다.
func (d *Dispatcher) handleQuota(r *jobRun, res jobTurn, err error) turnOutcome {
	until := float64(time.Now().Add(quotaCooldown).UnixNano()) / 1e9
	_ = d.Board.SetCooldown(r.agentID, until)
	_, _ = d.Board.UpdateOwnedJob(r.t.taskID, runnerID, func(t *board.Task) error {
		if t.Job.Attempts > 0 {
			t.Job.Attempts-- // 한도 오류 턴은 일을 하지 못했으니 시도로 세지 않는다
		}
		return nil
	})
	reason := fmt.Sprintf("%s 사용량 한도: %v", r.agentID, err)
	if d.failOver(r, reason, "") {
		return turnOutcome{}
	}
	_, uerr := d.Board.UpdateOwnedJob(r.t.taskID, runnerID, func(t *board.Task) error {
		t.Job.Phase, t.Job.NotBefore = board.JobSuspended, until
		t.Job.LastError = "보류: " + reason + " — " + time.Unix(int64(until), 0).Format("2006-01-02 15:04:05") + " 이후 다시 시도"
		return nil
	})
	out := agyResult(r.agentID, r.t, res, "")
	out.StopReason = "suspended"
	if uerr != nil {
		out.BoardWarning = uerr.Error()
	}
	r.handOff = true
	return turnOutcome{done: true, out: out}
}
