package board

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// 자동 배정 스케줄러(#108) 상태 및 배정 불가 사유 코드
const (
	ScheduleStatusActive    = "active"
	ScheduleStatusIdle      = "idle"
	ScheduleStatusBlocked   = "blocked"
	ScheduleStatusCompleted = "completed"

	ReasonDispatched        = "dispatched"
	ReasonNoWork            = "no_work"
	ReasonAwaitingApproval  = "awaiting_approval"
	ReasonWaitingDependency = "waiting_dependency"
	ReasonDependencyBlocked = "dependency_blocked"
	ReasonPermissionDenied  = "permission_denied"
	ReasonQuotaLimited      = "quota_limited"
	ReasonPoolFull          = "pool_full"
	ReasonNoCapableAgent    = "no_capable_agent"
	ReasonAllCompleted      = "all_completed"
)

var (
	// ErrNoQueue 는 자동 배정 대기열 명세가 없는 태스크를 승인·조작하려 할 때 반환한다
	ErrNoQueue = errors.New("대기열 작업이 아님")
	// ErrTaskNotQueued 는 이미 배정됐거나 끝난 작업을 승인하려 할 때 반환한다
	ErrTaskNotQueued = errors.New("대기 상태(submitted)의 작업만 승인할 수 있음")
	// ErrCyclicDependency 는 작업 DAG 에 순환 의존이 있을 때 반환한다
	ErrCyclicDependency = errors.New("작업 의존성에 순환이 있음")
)

// TaskQueue 는 자동 배정 스케줄러(#108)가 평가하는 대기 작업 명세다.
type TaskQueue struct {
	Approved             bool     `json:"approved"`
	ApprovedBy           string   `json:"approved_by,omitempty"`
	ApprovedAt           float64  `json:"approved_at,omitempty"`
	Priority             int      `json:"priority,omitempty"`
	DependsOn            []string `json:"depends_on,omitempty"`
	Agents               []string `json:"agents,omitempty"`
	RequiredCapabilities []string `json:"required_capabilities,omitempty"`
	IssueRef             string   `json:"issue_ref,omitempty"`
	Scope                string   `json:"scope,omitempty"`
	Prompt               string   `json:"prompt"`
	Cwd                  string   `json:"cwd,omitempty"`
	WorktreeBase         string   `json:"worktree_base,omitempty"`
	Mode                 string   `json:"mode,omitempty"`
	Sandbox              string   `json:"sandbox,omitempty"`
	PermissionMode       string   `json:"permission_mode,omitempty"`
	ReadOnly             bool     `json:"read_only,omitempty"`
	Model                string   `json:"model,omitempty"`
	Verify               string   `json:"verify,omitempty"`
	Resume               string   `json:"resume,omitempty"`
	UntilDone            *bool    `json:"until_done,omitempty"`
	MaxAttempts          int      `json:"max_attempts,omitempty"`
	Fallback             []string `json:"fallback,omitempty"`
	Judge                string   `json:"judge,omitempty"`
	RequireEvidence      *bool    `json:"require_evidence,omitempty"`
	HoldLease            bool     `json:"hold_lease,omitempty"`
	DispatchCount        int      `json:"dispatch_count,omitempty"`
	DispatchedAt         float64  `json:"dispatched_at,omitempty"`
	DispatchedBy         string   `json:"dispatched_by,omitempty"`
	BlockedReason        string   `json:"blocked_reason,omitempty"`
	BlockedDetail        string   `json:"blocked_detail,omitempty"`
}

// ScopeSummary 는 사용자 작업 범위(scope)별 진행 현황이다(#108).
type ScopeSummary struct {
	Scope         string  `json:"scope"`
	Total         int     `json:"total"`
	Completed     int     `json:"completed"`
	Failed        int     `json:"failed"`
	Canceled      int     `json:"canceled"`
	Pending       int     `json:"pending"`
	Working       int     `json:"working"`
	InputRequired int     `json:"input_required"`
	AllDone       bool    `json:"all_done"`
	ReportedAt    float64 `json:"reported_at,omitempty"`
}

// SchedulerState 는 자동 배정 스케줄러가 보드와 모니터에 남기는 최신 평가 상태다(#108).
type SchedulerState struct {
	EvaluatedAt    float64        `json:"evaluated_at,omitempty"`
	Status         string         `json:"status"`
	Reason         string         `json:"reason"`
	Detail         string         `json:"detail,omitempty"`
	Pending        int            `json:"pending"`
	Ready          int            `json:"ready"`
	Running        int            `json:"running"`
	Blocked        int            `json:"blocked"`
	Completed      int            `json:"completed"`
	Failed         int            `json:"failed"`
	BlockedReasons map[string]int `json:"blocked_reasons,omitempty"`
	Scopes         []ScopeSummary `json:"scopes,omitempty"`
}

// CompletedScopeReport 는 범위 안 작업이 모두 끝났을 때 완료 보고를 보내기 위한 요약이다.
type CompletedScopeReport struct {
	Scope     string
	Recipient string
	Summary   ScopeSummary
	Tasks     []Task
}

// EnqueueTask 는 대기열에 새 작업을 등록한다. 승인되지 않은 작업은 awaiting_approval 사유를 남긴다.
func (b *Board) EnqueueTask(creator, title string, q TaskQueue) (Task, error) {
	q.Prompt = strings.TrimSpace(q.Prompt)
	if q.Prompt == "" {
		return Task{}, fmt.Errorf("queue: prompt 가 필요합니다")
	}
	if creator == "" {
		creator = "user"
	}
	q.DependsOn = dedupeTrim(q.DependsOn)
	q.Agents = dedupeTrim(q.Agents)
	q.RequiredCapabilities = dedupeTrim(q.RequiredCapabilities)
	q.Fallback = dedupeTrim(q.Fallback)
	q.IssueRef = strings.TrimSpace(q.IssueRef)
	q.Scope = strings.TrimSpace(q.Scope)

	var out Task
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		taskID, err := newID("task")
		if err != nil {
			return err
		}
		if err := validateNoCycle(taskID, q.DependsOn, st.Tasks); err != nil {
			return err
		}
		now := nowSeconds()
		if q.Approved {
			if q.ApprovedBy == "" {
				q.ApprovedBy = creator
			}
			q.ApprovedAt = now
			q.BlockedReason, q.BlockedDetail = "", ""
		} else {
			q.BlockedReason = ReasonAwaitingApproval
			q.BlockedDetail = "사용자 승인 대기 중"
		}
		if title == "" {
			title = q.Prompt
		}
		created := Task{
			TaskID:    taskID,
			Creator:   creator,
			Title:     truncateRunes(title, 60),
			State:     "submitted",
			Queue:     &q,
			Artifacts: []Artifact{},
			CreatedAt: now,
			UpdatedAt: now,
		}
		st.Tasks = append(st.Tasks, created)
		if st.ReportedScopes != nil {
			delete(st.ReportedScopes, scopeKey(q.Scope))
		}
		if err := b.save(st); err != nil {
			return err
		}
		out = created
		return nil
	})
	return out, err
}

// ApproveTask 는 대기 상태의 작업에 사용자/지휘자 승인을 기록한다.
func (b *Board) ApproveTask(taskID, actor string) (Task, error) {
	if actor == "" {
		actor = "user"
	}
	var out Task
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		idx := findTask(st.Tasks, taskID)
		if idx < 0 {
			return fmt.Errorf("%s: %w", taskID, ErrTaskNotFound)
		}
		t := &st.Tasks[idx]
		if t.Queue == nil {
			return fmt.Errorf("%s: %w", taskID, ErrNoQueue)
		}
		if t.State != "submitted" {
			return fmt.Errorf("%s (%s): %w", taskID, t.State, ErrTaskNotQueued)
		}
		now := nowSeconds()
		t.Queue.Approved = true
		t.Queue.ApprovedBy = actor
		t.Queue.ApprovedAt = now
		t.Queue.BlockedReason, t.Queue.BlockedDetail = "", ""
		t.UpdatedAt = now
		if st.ReportedScopes != nil {
			delete(st.ReportedScopes, scopeKey(t.Queue.Scope))
		}
		if err := b.save(st); err != nil {
			return err
		}
		out = attachMessages(*t, st.Messages)
		return nil
	})
	return out, err
}

// SchedulerStatus 는 보드에 저장된 최신 스케줄러 상태와 대기열 작업 목록을 돌려준다.
func (b *Board) SchedulerStatus() (SchedulerState, []Task, error) {
	var state SchedulerState
	var queued []Task
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		for _, t := range st.Tasks {
			if t.Queue != nil {
				queued = append(queued, attachMessages(t, st.Messages))
			}
		}
		if st.Scheduler != nil {
			state = *st.Scheduler
		} else {
			state = SchedulerState{Status: ScheduleStatusIdle, Reason: ReasonNoWork}
		}
		return nil
	})
	if queued == nil {
		queued = []Task{}
	}
	return state, queued, err
}

func dedupeTrim(items []string) []string {
	var out []string
	for _, item := range items {
		if trimmed := strings.TrimSpace(item); trimmed != "" && !slices.Contains(out, trimmed) {
			out = append(out, trimmed)
		}
	}
	return out
}

func scopeKey(scope string) string {
	if s := strings.TrimSpace(scope); s != "" {
		return s
	}
	return "default"
}

func validateNoCycle(newID string, deps []string, tasks []Task) error {
	if slices.Contains(deps, newID) {
		return fmt.Errorf("%s -> %s: %w", newID, newID, ErrCyclicDependency)
	}
	adj := make(map[string][]string, len(tasks)+1)
	for _, t := range tasks {
		if t.Queue != nil && len(t.Queue.DependsOn) > 0 {
			adj[t.TaskID] = t.Queue.DependsOn
		}
	}
	adj[newID] = deps
	visited := make(map[string]bool)
	stack := append([]string(nil), deps...)
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur == newID {
			return fmt.Errorf("%s: %w", newID, ErrCyclicDependency)
		}
		if visited[cur] {
			continue
		}
		visited[cur] = true
		stack = append(stack, adj[cur]...)
	}
	return nil
}
