package dispatch

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/notify"
)

var (
	notifyRetryDelay     = notify.DefaultRetryDelay
	notifyAttemptTimeout = notify.DefaultTimeout
	notifyResolveProject = notify.ResolveProject
)

// notifyJob 은 보드에 저장된 작업의 시작 시각을 읽어 상태 변화 알림을 비동기로 보낸다.
// 알림 실패는 로그에만 남기고 작업 상태 전이를 막지 않는다(#93).
func (d *Dispatcher) notifyJob(policy *jobsConfig, taskID, agentID, state, cwd, summary string) {
	cfg := d.resolveNotifyConfig(policy)
	if cfg == nil || !cfg.Enabled || !cfg.AllowsState(state) {
		return
	}
	var dur time.Duration
	if task, err := d.Board.GetTask(taskID); err == nil {
		dur = taskDuration(task)
		if cwd == "" && task.Job != nil {
			cwd = task.Job.Cwd
		}
	}
	d.sendJobNotify(policy, notify.Event{
		TaskID:   taskID,
		Agent:    agentID,
		State:    state,
		Cwd:      cwd,
		Summary:  summary,
		Duration: dur,
	})
}

// notifyTask 은 이미 읽은 board.Task 로 상태 변화 알림을 비동기로 보낸다.
func (d *Dispatcher) notifyTask(policy *jobsConfig, task board.Task, state, summary string) {
	agentID := task.Assignee
	cwd := ""
	if task.Job != nil {
		if task.Job.Agent != "" {
			agentID = task.Job.Agent
		}
		cwd = task.Job.Cwd
	}
	d.sendJobNotify(policy, notify.Event{
		TaskID:   task.TaskID,
		Agent:    agentID,
		State:    state,
		Cwd:      cwd,
		Summary:  summary,
		Duration: taskDuration(task),
	})
}

// notifyCoordinator 는 지휘권 변경(claim·handoff·만료) 이벤트를 #93 알림 훅으로 비동기 전송한다(#103).
func (d *Dispatcher) notifyCoordinator(agentID string, term uint64, summary string) {
	taskID := "coord"
	if term > 0 {
		taskID = fmt.Sprintf("term-%d", term)
	}
	d.sendJobNotify(nil, notify.Event{
		TaskID:  taskID,
		Agent:   agentID,
		State:   notify.StateCoordinator,
		Cwd:     d.DefaultCwd,
		Summary: summary,
	})
}

func (d *Dispatcher) sendJobNotify(policy *jobsConfig, ev notify.Event) {
	cfg := d.resolveNotifyConfig(policy)
	if cfg == nil || !cfg.Enabled || !cfg.AllowsState(ev.State) {
		return
	}
	n := d.Notifier
	if n == nil {
		var err error
		n, err = notify.New(*cfg)
		if err != nil {
			log.Printf("dok3orchestrator notify init failed (task=%s state=%s): %v", ev.TaskID, ev.State, err)
			return
		}
		if n == nil {
			return
		}
	}
	ev.Summary = notify.Summarize(ev.Summary, notify.DefaultSummaryLimit)
	retryDelay := notifyRetryDelay
	attemptTimeout := notifyAttemptTimeout
	resolveProject := notifyResolveProject
	ctx := d.notifyContext()
	if ctx.Err() != nil {
		return
	}
	d.notifyWG.Add(1)
	go func() {
		defer d.notifyWG.Done()
		if ctx.Err() != nil {
			return
		}
		if ev.Project == "" {
			ev.Project = resolveProject(ctx, ev.Cwd)
		}
		if ctx.Err() != nil {
			return
		}
		if err := notify.Deliver(ctx, n, ev, retryDelay, attemptTimeout); err != nil {
			log.Printf("dok3orchestrator notify failed (task=%s agent=%s state=%s): %v", ev.TaskID, ev.Agent, ev.State, err)
		}
	}()
}

func (d *Dispatcher) resolveNotifyConfig(policy *jobsConfig) *notify.Config {
	if policy != nil {
		return policy.Notify
	}
	cfg, err := loadJobsConfig()
	if err != nil {
		log.Printf("dok3orchestrator notify config load failed: %v", err)
		return nil
	}
	return cfg.Notify
}

func (d *Dispatcher) notifyContext() context.Context {
	d.notifyMu.Lock()
	defer d.notifyMu.Unlock()
	if d.notifyCtx == nil {
		d.notifyCtx, d.notifyCancel = context.WithCancel(context.Background())
	}
	return d.notifyCtx
}

func (d *Dispatcher) cancelNotify() {
	d.notifyMu.Lock()
	if d.notifyCtx == nil {
		d.notifyCtx, d.notifyCancel = context.WithCancel(context.Background())
	}
	cancel := d.notifyCancel
	d.notifyMu.Unlock()
	cancel()
}

func taskDuration(task board.Task) time.Duration {
	if task.CreatedAt <= 0 || task.UpdatedAt < task.CreatedAt {
		return 0
	}
	return time.Duration((task.UpdatedAt - task.CreatedAt) * float64(time.Second))
}
