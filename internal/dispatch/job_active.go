package dispatch

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// TaskListSummary 는 필터된 태스크 목록의 상태별 집계다(#100 재접속 확인).
type TaskListSummary struct {
	Working       int `json:"working"`
	Suspended     int `json:"suspended"`
	Completed     int `json:"completed"`
	InputRequired int `json:"input_required"`
	Failed        int `json:"failed"`
	Canceled      int `json:"canceled"`
	Submitted     int `json:"submitted"`
}

func (d *Dispatcher) registerActiveJob(taskID string, cancel context.CancelFunc) {
	if taskID == "" || cancel == nil {
		return
	}
	d.activeMu.Lock()
	if d.activeJobs == nil {
		d.activeJobs = make(map[string]context.CancelFunc)
	}
	d.activeJobs[taskID] = cancel
	d.activeMu.Unlock()
}

func (d *Dispatcher) unregisterActiveJob(taskID string) {
	if taskID == "" {
		return
	}
	d.activeMu.Lock()
	delete(d.activeJobs, taskID)
	d.activeMu.Unlock()
}

func (d *Dispatcher) isActiveJob(taskID string) bool {
	if taskID == "" {
		return false
	}
	d.activeMu.Lock()
	_, ok := d.activeJobs[taskID]
	d.activeMu.Unlock()
	return ok
}

func (d *Dispatcher) cancelActiveJob(taskID string) bool {
	if taskID == "" {
		return false
	}
	d.activeMu.Lock()
	cancel := d.activeJobs[taskID]
	d.activeMu.Unlock()
	if cancel == nil {
		return false
	}
	cancel()
	return true
}

// notifyCoordinatorOnFinish 는 원래 위임자 대신 활성 지휘권 리스 보유자(coord.json)에게
// 작업 완료·중단 결과를 sync 메시지로 전달해 남은 에이전트가 다음 단계를 이어가게 한다(#100).
// 원래 위임자에게는 FinishOwnedJob 이 보낸 reply 가 그대로 남아 재접속 시 즉시 조회된다.
func (d *Dispatcher) notifyCoordinatorOnFinish(taskID, workerAgent, origFrom, state, content string) {
	lease, err := d.Board.GetCoordinator()
	if err != nil || lease == nil || board.CoordinatorStatus(lease, time.Now()) != "active" {
		return
	}
	if lease.Leader == "" || lease.Leader == origFrom || lease.Leader == workerAgent {
		return
	}
	from := workerAgent
	if from == "" {
		from = "user"
	}
	body := fmt.Sprintf("[지휘자 승계 전달] task=%s 상태=%s (원래 위임자: %s, 작업자: %s)\n\n%s",
		taskID, state, origFrom, from, strings.TrimSpace(content))
	_, _ = d.Board.SendMessage(from, lease.Leader, body, "sync", taskID)
}

func summarizeTasks(tasks []board.Task) *TaskListSummary {
	s := &TaskListSummary{}
	for _, t := range tasks {
		switch t.State {
		case "working":
			if t.Job != nil && t.Job.Phase == board.JobSuspended {
				s.Suspended++
			} else {
				s.Working++
			}
		case "completed":
			s.Completed++
		case "input-required":
			s.InputRequired++
		case "failed":
			s.Failed++
		case "canceled":
			s.Canceled++
		case "submitted":
			s.Submitted++
		}
	}
	return s
}

func filterTasks(all []board.Task, creator, assignee, stateFilter string) []board.Task {
	out := make([]board.Task, 0, len(all))
	for _, t := range all {
		if creator != "" && t.Creator != creator {
			continue
		}
		if assignee != "" && t.Assignee != assignee {
			continue
		}
		if !matchesStateFilter(t, stateFilter) {
			continue
		}
		out = append(out, t)
	}
	return out
}

func matchesStateFilter(t board.Task, stateFilter string) bool {
	switch stateFilter {
	case "":
		return true
	case "active":
		return t.State == "working" || t.State == "submitted" || t.State == "input-required"
	case "suspended":
		return t.State == "working" && t.Job != nil && t.Job.Phase == board.JobSuspended
	default:
		return t.State == stateFilter
	}
}

func agyResult(agentID string, t agyTurn, res jobTurn, warning string) AgyDelegateResult {
	return AgyDelegateResult{
		extra: res, Agent: agentID, Protocol: agyProtocol, SessionID: res.SessionID, SessionName: t.sessionName,
		TaskID: t.taskID, BoardWarning: warning, Response: res.Response, ToolCalls: res.ToolCalls,
		StopReason: res.StopReason, ReusedProcess: res.ReusedProcess,
	}
}

// beginJobAttempt 는 소유자 검사 후 단계를 running 으로 두고, 턴을 돌릴 때만 시도 횟수를 올린다
func (d *Dispatcher) beginJobAttempt(taskID string, countTurn bool) (board.TaskJob, error) {
	t, err := d.Board.UpdateOwnedJob(taskID, runnerID, func(t *board.Task) error {
		if countTurn {
			t.Job.Attempts++
		}
		t.Job.Phase, t.Job.NotBefore, t.Job.FreshResume = board.JobRunning, 0, false
		t.State = "working"
		return nil
	})
	if err != nil {
		return board.TaskJob{}, err
	}
	return *t.Job, nil
}
