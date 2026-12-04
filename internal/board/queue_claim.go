package board

import (
	"fmt"
	"sort"
)

// QueueClaimRequest 는 ClaimQueuedTasks 호출 시 전달하는 실행 환경 정보다.
type QueueClaimRequest struct {
	Runner   string
	PID      int
	Actor    string
	Families map[string]string
}

// QueueAssignment 는 스케줄러가 고른 에이전트와 실행 명세다.
type QueueAssignment struct {
	Agent string
	Job   TaskJob
}

// QueueEvalContext 는 잠금 안에서 풀 한도·유휴 작업자·쿨다운을 조회하는 뷰다.
type QueueEvalContext struct {
	now        float64
	cfg        poolConfig
	families   map[string]string
	counts     map[string]poolCounts
	total      poolCounts
	busyAgents map[string]bool
	cooldowns  map[string]float64
}

// Now 는 평가 기준 시각(Unix 초)을 돌려준다.
func (c *QueueEvalContext) Now() float64 { return c.now }

// IsBusy 는 해당 에이전트가 현재 신선한 working 작업을 실행 중인지 알려 준다.
func (c *QueueEvalContext) IsBusy(agent string) bool { return c.busyAgents[agent] }

// CooldownUntil 은 에이전트 쿨다운 만료 시각(Unix 초)을 돌려준다. 쿨다운 중이 아니면 0 이다.
func (c *QueueEvalContext) CooldownUntil(agent string) float64 {
	if v := c.cooldowns[agent]; v > c.now {
		return v
	}
	return 0
}

// HasSlot 은 전체 풀 상한과 해당 에이전트 계열 상한에 빈 슬롯이 있는지 확인한다.
func (c *QueueEvalContext) HasSlot(agent string) bool {
	if c.cfg.MaxTotal != nil && c.total.running >= *c.cfg.MaxTotal {
		return false
	}
	family := familyFor(c.families, agent)
	if bounds := c.cfg.bounds(family); bounds != nil && c.counts[family].running >= bounds.Max {
		return false
	}
	return true
}

func (c *QueueEvalContext) reserve(agent string) {
	c.busyAgents[agent] = true
	family := familyFor(c.families, agent)
	cnt := c.counts[family]
	cnt.running++
	c.counts[family] = cnt
	c.total.running++
}

// QueuePicker 는 준비된 작업 하나에 에이전트를 배정하거나, 배정 불가 사유를 돌려준다.
type QueuePicker func(t Task, ctx *QueueEvalContext) (QueueAssignment, string, string)

// QueueClaimResult 는 ClaimQueuedTasks 의 결과다.
type QueueClaimResult struct {
	Claimed         []Task
	Scheduler       SchedulerState
	CompletedScopes []CompletedScopeReport
}

// ClaimQueuedTasks 는 보드·풀 잠금 안에서 승인된 대기 작업을 우선순위·의존성 순으로 평가해
// 가용한 에이전트에 원자적으로 배정한다. 재시작·지휘권 변경 중에도 같은 작업을 두 번 배정하지 않는다(#108).
func (b *Board) ClaimQueuedTasks(req QueueClaimRequest, pick QueuePicker) (QueueClaimResult, error) {
	var out QueueClaimResult
	err := b.withPoolState(func(_ string, cfg poolConfig, st *boardState) error {
		if !hasAnyQueuedTask(st.Tasks) && st.Scheduler == nil {
			out.Scheduler = SchedulerState{Status: ScheduleStatusIdle, Reason: ReasonNoWork}
			return nil
		}
		now := nowSeconds()
		evalCtx := newQueueEvalContext(st, cfg, req.Families, now, cfg.staleCutoff())
		byID := indexTasksByID(st.Tasks)

		dirty := false
		for _, idx := range sortedQueueCandidates(st.Tasks) {
			t := &st.Tasks[idx]
			if t.Job != nil || t.Queue.DispatchCount > 0 {
				continue // 이미 배정된 작업은 중복 배정하지 않는다
			}
			claimed, changed, err := evaluateQueuedCandidate(st, t, byID, evalCtx, req, pick, now)
			if err != nil {
				return err
			}
			if changed {
				dirty = true
			}
			if claimed {
				out.Claimed = append(out.Claimed, *t)
			}
		}

		summary, completed := buildSchedulerSummary(st, now, len(out.Claimed))
		out.Scheduler = summary
		out.CompletedScopes = completed
		if dirty || len(completed) > 0 || schedulerChanged(st.Scheduler, summary) {
			copied := summary
			st.Scheduler = &copied
			return b.save(*st)
		}
		return nil
	})
	return out, err
}

func evaluateQueuedCandidate(st *boardState, t *Task, byID map[string]*Task, evalCtx *QueueEvalContext, req QueueClaimRequest, pick QueuePicker, now float64) (bool, bool, error) {
	if !t.Queue.Approved {
		return false, setBlocked(t.Queue, ReasonAwaitingApproval, "사용자 승인 대기 중"), nil
	}
	if reason, detail := evalDependencies(t.Queue.DependsOn, byID); reason != "" {
		return false, setBlocked(t.Queue, reason, detail), nil
	}
	assign, reason, detail := pick(*t, evalCtx)
	if assign.Agent == "" {
		if reason == "" {
			reason = ReasonPoolFull
		}
		return false, setBlocked(t.Queue, reason, detail), nil
	}
	if err := applyClaim(st, t, assign, req, now); err != nil {
		return false, false, err
	}
	evalCtx.reserve(assign.Agent)
	return true, true, nil
}

func hasAnyQueuedTask(tasks []Task) bool {
	for i := range tasks {
		if tasks[i].Queue != nil {
			return true
		}
	}
	return false
}

func indexTasksByID(tasks []Task) map[string]*Task {
	byID := make(map[string]*Task, len(tasks))
	for i := range tasks {
		byID[tasks[i].TaskID] = &tasks[i]
	}
	return byID
}

func newQueueEvalContext(st *boardState, cfg poolConfig, families map[string]string, now, cutoff float64) *QueueEvalContext {
	counts, total := countPoolTasks(st.Tasks, families, cutoff)
	busy := make(map[string]bool)
	for _, t := range st.Tasks {
		if t.State == "working" && t.UpdatedAt > cutoff && t.Assignee != "" {
			busy[t.Assignee] = true
		}
	}
	return &QueueEvalContext{
		now: now, cfg: cfg, families: families, counts: counts, total: total,
		busyAgents: busy, cooldowns: st.Cooldowns,
	}
}

func sortedQueueCandidates(tasks []Task) []int {
	var idx []int
	for i := range tasks {
		if tasks[i].State == "submitted" && tasks[i].Queue != nil {
			idx = append(idx, i)
		}
	}
	sort.Slice(idx, func(a, b int) bool {
		ta, tb := tasks[idx[a]], tasks[idx[b]]
		if ta.Queue.Priority != tb.Queue.Priority {
			return ta.Queue.Priority > tb.Queue.Priority
		}
		if ta.CreatedAt != tb.CreatedAt {
			return ta.CreatedAt < tb.CreatedAt
		}
		return ta.TaskID < tb.TaskID
	})
	return idx
}

func evalDependencies(deps []string, byID map[string]*Task) (string, string) {
	var waiting []string
	for _, depID := range deps {
		dep, ok := byID[depID]
		if !ok {
			return ReasonDependencyBlocked, fmt.Sprintf("선행 작업 %s 없음", depID)
		}
		switch dep.State {
		case "completed":
		case "failed", "canceled":
			return ReasonDependencyBlocked, fmt.Sprintf("선행 작업 %s 종료(%s)", depID, dep.State)
		default:
			waiting = append(waiting, depID)
		}
	}
	if len(waiting) > 0 {
		return ReasonWaitingDependency, fmt.Sprintf("선행 작업 완료 대기: %s", waiting[0])
	}
	return "", ""
}

func setBlocked(q *TaskQueue, reason, detail string) bool {
	if q.BlockedReason == reason && q.BlockedDetail == detail {
		return false
	}
	q.BlockedReason, q.BlockedDetail = reason, detail
	return true
}

func applyClaim(st *boardState, t *Task, assign QueueAssignment, req QueueClaimRequest, now float64) error {
	job := assign.Job
	job.Agent = assign.Agent
	job.Phase = JobRunning
	job.Runner = req.Runner
	job.RunnerPID = req.PID
	t.State = "working"
	t.Assignee = assign.Agent
	t.Job = &job
	t.Queue.DispatchCount++
	t.Queue.DispatchedAt = now
	t.Queue.DispatchedBy = req.Actor
	t.Queue.BlockedReason, t.Queue.BlockedDetail = "", ""
	t.UpdatedAt = now
	from := req.Actor
	if from == "" {
		from = t.Creator
	}
	_, err := addMessageReply(st, from, assign.Agent, job.Prompt, "delegate", t.TaskID, "working", "", "", "", ContractOff)
	return err
}
