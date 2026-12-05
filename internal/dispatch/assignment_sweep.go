package dispatch

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/notify"
)

// AssignmentSweepReport 는 주기 감시(WatchJobs)에서 처리한 양방향 배정 점검 요약이다(#112).
type AssignmentSweepReport struct {
	UnansweredWorkRequests int `json:"unanswered_work_requests"`
	UnresponsiveRollcalls  int `json:"unresponsive_rollcalls"`
	ProgressProbesSent     int `json:"progress_probes_sent"`
	AutoIdleRequestsSent   int `json:"auto_idle_requests_sent"`
}

// SweepRollcalls 는 3분 이상 무응답인 점호 대상을 unresponsive 로 표시하고 알림을 보낸다(#112).
func (d *Dispatcher) SweepRollcalls(now time.Time) ([]RollcallResult, error) {
	updated, err := d.Board.ExpireRollcalls(now)
	if err != nil || len(updated) == 0 {
		return []RollcallResult{}, err
	}
	cfg, _ := loadJobsConfig()
	out := make([]RollcallResult, 0, len(updated))
	for _, rc := range updated {
		var silent []string
		for _, t := range rc.Targets {
			if t.Status == board.RollcallUnresponsive {
				silent = append(silent, targetLabel(t.Agent, t.Session))
			}
		}
		if len(silent) > 0 {
			d.sendJobNotify(&cfg, notify.Event{
				TaskID:  rc.RollcallID,
				Agent:   rc.Initiator,
				State:   notify.StateInputRequired,
				Cwd:     d.DefaultCwd,
				Summary: fmt.Sprintf("점호(%s) 무응답(unresponsive): %s", rc.RollcallID, strings.Join(silent, ", ")),
			})
		}
		out = append(out, summarizeRollcall(rc, nil))
	}
	return out, nil
}

// CheckStaleProgress 는 stall_timeout 을 기다리지 않고 after(기본 10분) 이상 보드 갱신이 없는 working 작업에 직접 진척을 묻는다(#112).
func (d *Dispatcher) CheckStaleProgress(now time.Time, after time.Duration) (*board.Rollcall, []board.Message, error) {
	stale, err := d.Board.StaleWorkingTasks(now, after)
	if err != nil || len(stale) == 0 {
		return nil, nil, err
	}
	initiator := d.activeCoordinatorOrUser()
	cards := agents.Cards()
	avail := map[string]string{}
	for _, c := range cards {
		avail[c.ID] = c.Availability
	}
	specs := make([]board.RollcallTargetSpec, 0, len(stale))
	for _, t := range stale {
		session := t.SessionRef
		if t.Job != nil && t.Job.SessionName != "" {
			session = t.Job.SessionName
		}
		specs = append(specs, board.RollcallTargetSpec{
			Agent:        t.Assignee,
			Session:      session,
			TaskID:       t.TaskID,
			Availability: avail[t.Assignee],
		})
	}
	cfg, _ := loadJobsConfig()
	rc, msgs, err := d.Board.StartRollcall(initiator, board.RollcallKindProgressCheck, specs, cfg.rollcallTimeout(), progressCheckPrompt)
	if err != nil {
		return nil, nil, err
	}
	return &rc, msgs, nil
}

// SweepIdleSessions 는 auto_request_work 가 켜졌을 때 idle_threshold(기본 5분) 이상 노는 열린 세션에 자동으로 request_work 를 보낸다(#112).
func (d *Dispatcher) SweepIdleSessions(now time.Time) (int, error) {
	cfg, err := loadJobsConfig()
	if err != nil || !cfg.autoRequestWork() {
		return 0, nil
	}
	snap, err := d.Board.Snapshot()
	if err != nil {
		return 0, err
	}
	cutoff := float64(now.UnixNano())/1e9 - cfg.idleThreshold().Seconds()
	sent := 0
	for _, sess := range snap.Sessions {
		if sess.Closed || sess.UpdatedAt > cutoff || sessionHasWorkingTask(snap.Tasks, sess) {
			continue
		}
		if hasOpenWorkRequest(snap.WorkRequests, sess.Agent, sess.Name) {
			continue
		}
		to := d.resolveWorkRequestTarget(sess.Agent)
		if _, _, err := d.Board.RecordWorkRequest(context.Background(), board.WorkRequest{
			FromAgent:    sess.Agent,
			ToAgent:      to,
			Session:      sess.Name,
			Capabilities: capabilitiesForAgent(sess.Agent),
			ActiveTasks:  -1,
		}, "세션 유휴 임계 경과 자동 일 요청(#112)", cfg.workResponseTimeout()); err == nil {
			sent++
		}
	}
	return sent, nil
}

// SweepAssignments 는 WatchJobs 주기에서 미응답 일 요청·무응답 점호·장기 무갱신 작업·유휴 세션을 한 번에 점검한다(#112).
func (d *Dispatcher) SweepAssignments(now time.Time) (AssignmentSweepReport, error) {
	var rep AssignmentSweepReport
	if wr, err := d.SweepWorkRequests(now); err == nil {
		rep.UnansweredWorkRequests = len(wr.Unanswered)
	}
	if rcs, err := d.SweepRollcalls(now); err == nil {
		rep.UnresponsiveRollcalls = len(rcs)
	}
	cfg, _ := loadJobsConfig()
	if _, msgs, err := d.CheckStaleProgress(now, cfg.progressCheckAfter()); err == nil {
		rep.ProgressProbesSent = len(msgs)
	}
	if n, err := d.SweepIdleSessions(now); err == nil {
		rep.AutoIdleRequestsSent = n
	}
	return rep, nil
}

func sessionHasWorkingTask(tasks []board.Task, sess board.NamedSession) bool {
	for _, t := range tasks {
		if t.State != "working" || t.Assignee != sess.Agent {
			continue
		}
		if t.SessionRef == sess.SessionID || t.SessionRef == sess.Name || (t.Job != nil && t.Job.SessionName == sess.Name) {
			return true
		}
	}
	return false
}
