package dispatch

import (
	"context"
	"os"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// DispatchedTask 는 스케줄러가 방금 에이전트에 배정한 작업 요약이다.
type DispatchedTask struct {
	TaskID       string `json:"task_id"`
	Agent        string `json:"agent"`
	WorktreeBase string `json:"worktree_base,omitempty"`
}

// ScheduleReport 는 ScheduleTasks 실행 결과다.
type ScheduleReport struct {
	Dispatched []DispatchedTask     `json:"dispatched"`
	Scheduler  board.SchedulerState `json:"scheduler"`
}

// ScheduleTasks 는 실행 가능한 대기 작업을 평가해 가용한 에이전트에 즉시 배정한다(#108).
func (d *Dispatcher) ScheduleTasks() (ScheduleReport, error) {
	return d.ScheduleTasksContext(context.Background())
}

// ScheduleTasksContext 는 컨텍스트의 권한 정보를 유지한 채 대기 작업을 평가·배정한다.
func (d *Dispatcher) ScheduleTasksContext(ctx context.Context) (ScheduleReport, error) {
	rep := ScheduleReport{Dispatched: []DispatchedTask{}}
	if d.Board == nil || d.closing.Load() {
		return rep, nil
	}
	cfg, err := loadJobsConfig()
	if err != nil {
		return rep, err
	}
	cards := agents.Cards()
	req := board.QueueClaimRequest{
		Runner:   runnerID,
		PID:      os.Getpid(),
		Actor:    d.schedulerActor(),
		Families: agents.Families(cards),
	}
	res, err := d.Board.ClaimQueuedTasks(req, func(t board.Task, eval *board.QueueEvalContext) (board.QueueAssignment, string, string) {
		return d.pickAgentForTask(ctx, t, cards, cfg, eval)
	})
	if err != nil {
		return rep, err
	}
	rep.Scheduler = res.Scheduler
	for _, ct := range res.Claimed {
		rep.Dispatched = append(rep.Dispatched, DispatchedTask{
			TaskID:       ct.TaskID,
			Agent:        ct.Assignee,
			WorktreeBase: ct.Queue.WorktreeBase,
		})
		taskCopy := ct
		d.goAsyncJob(ct.TaskID, func(actx context.Context) { d.runClaimedTask(actx, taskCopy, cfg) })
	}
	for _, done := range res.CompletedScopes {
		d.reportCompletedScope(done, cfg)
	}
	return rep, nil
}

// triggerSchedule 은 작업 완료·실패·인계·풀 변경 직후 비동기로 다음 대기 작업을 평가한다.
func (d *Dispatcher) triggerSchedule() {
	if d.Board == nil || d.closing.Load() || !d.Board.HasQueuedWork() {
		return
	}
	// taskID 가 없는 스케줄 재평가라 취소 핸들은 등록하지 않는다(goAsyncJob 은 빈 taskID 를 무시한다).
	d.goAsyncJob("", func(ctx context.Context) {
		_, _ = d.ScheduleTasksContext(ctx)
	})
}

func (d *Dispatcher) schedulerActor() string {
	if lease, err := d.Board.GetCoordinator(); err == nil && lease != nil && board.CoordinatorStatus(lease, time.Now()) == "active" {
		return lease.Leader
	}
	if d.Caller != "" {
		return d.Caller
	}
	return "scheduler"
}

func (d *Dispatcher) runClaimedTask(ctx context.Context, t board.Task, cfg jobsConfig) {
	cwd := t.Job.Cwd
	if cwd == "" {
		cwd = d.DefaultCwd
	}
	if t.Queue != nil && t.Queue.WorktreeBase != "" {
		var err error
		cwd, err = d.prepareQueuedWorktree(ctx, t, cwd)
		if err != nil {
			d.failClaimedTask(t, "워크트리 생성 실패: "+err.Error(), &cfg)
			return
		}
	}
	backend, mode, err := d.backendFor(t.Assignee, *t.Job)
	if err != nil {
		d.failClaimedTask(t, "실행기 준비 실패: "+err.Error(), &cfg)
		return
	}
	sid := t.SessionRef
	if card, ok := agents.Find(t.Assignee); ok && card.Executor != nil && card.Executor.Type == "pi" && sid == "" {
		sid = deterministicPiSessionID(t.Assignee, "", cwd, t.TaskID)
		_, _ = d.Board.UpdateOwnedJob(t.TaskID, runnerID, func(task *board.Task) error {
			task.SessionRef = sid
			return nil
		})
	}
	r := jobRun{
		agentID:       t.Assignee,
		backend:       backend,
		prompt:        t.Job.Prompt,
		sessionPolicy: &cfg,
		t: agyTurn{
			from:   t.Creator,
			cwd:    cwd,
			prompt: t.Job.Prompt,
			sid:    sid,
			mode:   mode,
			model:  t.Job.Model,
			taskID: t.TaskID,
		},
	}
	_, _ = d.runJob(ctx, r)
}

func (d *Dispatcher) prepareQueuedWorktree(ctx context.Context, t board.Task, source string) (string, error) {
	wctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	stopHeartbeat := d.keepDelegationAlive(wctx, t.TaskID)
	defer stopHeartbeat()
	commit, err := gitWorktree(wctx, source, "rev-parse", "--verify", "--end-of-options", t.Queue.WorktreeBase+"^{commit}")
	if err != nil {
		return "", err
	}
	root, err := d.Board.WorktreeRoot()
	if err != nil {
		return "", err
	}
	workspace, err := d.createTaskWorktree(wctx, source, root, t.TaskID, commit)
	if err != nil {
		return "", err
	}
	if _, err := d.Board.UpdateOwnedJob(t.TaskID, runnerID, func(task *board.Task) error {
		task.Job.Cwd = workspace.Path
		return nil
	}); err != nil {
		_ = discardUnpublishedWorktree(wctx, source, workspace.Path)
		return "", err
	}
	return workspace.Path, nil
}

func (d *Dispatcher) failClaimedTask(t board.Task, reason string, cfg *jobsConfig) {
	_ = d.Board.FinishOwnedJob(t.TaskID, runnerID, t.Assignee, t.Creator, reason, "failed", t.SessionRef, func(j *board.TaskJob) {
		j.Phase, j.LastError = board.JobDone, reason
	})
	d.notifyJob(cfg, t.TaskID, t.Assignee, "failed", t.Job.Cwd, reason)
	d.triggerSchedule()
}
