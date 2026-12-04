package monitor

import (
	"maps"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// SchedulerScope is the safe monitor view of one user scope in the auto-dispatch queue.
type SchedulerScope struct {
	Scope         string `json:"scope"`
	Total         int    `json:"total"`
	Completed     int    `json:"completed"`
	Failed        int    `json:"failed"`
	Canceled      int    `json:"canceled"`
	Pending       int    `json:"pending"`
	Working       int    `json:"working"`
	InputRequired int    `json:"input_required"`
	AllDone       bool   `json:"all_done"`
	ReportedAt    string `json:"reported_at,omitempty"`
}

// Scheduler is the safe monitor view of the auto-dispatch scheduler state(#108).
type Scheduler struct {
	EvaluatedAt    string           `json:"evaluated_at,omitempty"`
	Status         string           `json:"status"`
	Reason         string           `json:"reason"`
	Detail         string           `json:"detail,omitempty"`
	Pending        int              `json:"pending"`
	Ready          int              `json:"ready"`
	Running        int              `json:"running"`
	Blocked        int              `json:"blocked"`
	Completed      int              `json:"completed"`
	Failed         int              `json:"failed"`
	BlockedReasons map[string]int   `json:"blocked_reasons,omitempty"`
	Scopes         []SchedulerScope `json:"scopes,omitempty"`
}

func buildScheduler(raw *board.SchedulerState) *Scheduler {
	if raw == nil {
		return nil
	}
	out := &Scheduler{
		EvaluatedAt: formatSeconds(raw.EvaluatedAt),
		Status:      raw.Status,
		Reason:      raw.Reason,
		Detail:      raw.Detail,
		Pending:     raw.Pending,
		Ready:       raw.Ready,
		Running:     raw.Running,
		Blocked:     raw.Blocked,
		Completed:   raw.Completed,
		Failed:      raw.Failed,
	}
	if len(raw.BlockedReasons) > 0 {
		out.BlockedReasons = maps.Clone(raw.BlockedReasons)
	}
	if len(raw.Scopes) > 0 {
		out.Scopes = make([]SchedulerScope, 0, len(raw.Scopes))
		for _, sc := range raw.Scopes {
			out.Scopes = append(out.Scopes, SchedulerScope{
				Scope:         sc.Scope,
				Total:         sc.Total,
				Completed:     sc.Completed,
				Failed:        sc.Failed,
				Canceled:      sc.Canceled,
				Pending:       sc.Pending,
				Working:       sc.Working,
				InputRequired: sc.InputRequired,
				AllDone:       sc.AllDone,
				ReportedAt:    formatSeconds(sc.ReportedAt),
			})
		}
	}
	return out
}

func applyQueueMetadata(dst *Task, q *board.TaskQueue) {
	if q == nil {
		return
	}
	approved := q.Approved
	dst.Approved = &approved
	dst.Priority = q.Priority
	if len(q.DependsOn) > 0 {
		dst.DependsOn = append([]string(nil), q.DependsOn...)
	}
	dst.BlockedReason = q.BlockedReason
	dst.BlockedDetail = q.BlockedDetail
	dst.Scope = q.Scope
	dst.IssueRef = q.IssueRef
}
