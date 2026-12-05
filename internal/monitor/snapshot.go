// Package monitor builds a read-only A2A board view for external dashboards.
package monitor

import (
	"sort"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

const (
	// DefaultStaleAfter is the point where a working task is reported as stale.
	DefaultStaleAfter = board.DefaultPoolStaleAfter
	taskLimit         = 50
	sessionLimit      = 30
)

// Agent is the monitor view of one registered agent.
type Agent struct {
	Role                  string `json:"role,omitempty"`
	RoleUpdatedAt         string `json:"role_updated_at,omitempty"`
	Family                string `json:"family,omitempty"`
	Model                 string `json:"model,omitempty"`
	Icon                  string `json:"icon,omitempty"`
	Availability          string `json:"availability"`
	ResumeAt              string `json:"resume_at,omitempty"`
	StatusReason          string `json:"status_reason,omitempty"`
	AvailabilityUpdatedAt string `json:"availability_updated_at,omitempty"`
	CoordinatorCapable    bool   `json:"coordinator_capable"`
	ID                    string `json:"id"`
	Name                  string `json:"name"`
	Version               string `json:"version,omitempty"`
	State                 string `json:"state"`
	CurrentTaskID         string `json:"current_task_id,omitempty"`
	CurrentSession        string `json:"current_session,omitempty"`
	LastActivityAt        string `json:"last_activity_at,omitempty"`
	LastCoordinatorAt     string `json:"last_coordinator_at,omitempty"`
	IsCoordinator         bool   `json:"is_coordinator"`
}

// Task is the safe monitor view of a board task. Titles and message bodies are omitted because
// delegated messages are copied into task titles by the bridge.
type Task struct {
	GroupID       string   `json:"group_id,omitempty"`
	BaseCommit    string   `json:"base_commit,omitempty"`
	TaskID        string   `json:"task_id"`
	State         string   `json:"state"`
	Creator       string   `json:"creator"`
	Assignee      string   `json:"assignee"`
	CreatedAt     string   `json:"created_at,omitempty"`
	UpdatedAt     string   `json:"updated_at,omitempty"`
	Priority      int      `json:"priority,omitempty"`
	Approved      *bool    `json:"approved,omitempty"`
	DependsOn     []string `json:"depends_on,omitempty"`
	BlockedReason string   `json:"blocked_reason,omitempty"`
	BlockedDetail string   `json:"blocked_detail,omitempty"`
	Scope         string   `json:"scope,omitempty"`
	IssueRef      string   `json:"issue_ref,omitempty"`
}

// Session is the monitor view of a named session. Cwd and session IDs are omitted.
type Session struct {
	Name      string `json:"name"`
	Agent     string `json:"agent"`
	Mode      string `json:"mode,omitempty"`
	Model     string `json:"model,omitempty"`
	Closed    bool   `json:"closed"`
	CreatedAt string `json:"created_at,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// Coordinator is the monitor view of the orchestration lease.
type Coordinator struct {
	Status          string   `json:"status"`
	Leader          string   `json:"leader,omitempty"`
	Term            uint64   `json:"term,omitempty"`
	LeaseUntil      string   `json:"lease_until,omitempty"`
	UpdatedAt       string   `json:"updated_at,omitempty"`
	LastHeartbeat   string   `json:"last_heartbeat,omitempty"`
	AssignedBy      string   `json:"assigned_by,omitempty"`
	Revoked         string   `json:"revoked,omitempty"`
	Deputy          string   `json:"deputy,omitempty"`
	ActiveAgents    []string `json:"active_agents"`
	CapableOverride bool     `json:"coordinator_capable_override,omitempty"`
}

// Snapshot is a read-only monitoring response. Empty collections are encoded as [].
type Snapshot struct {
	Coordinator         *Coordinator     `json:"coordinator,omitempty"`
	Pool                board.PoolStatus `json:"pool"`
	GeneratedAt         string           `json:"generated_at"`
	StaleAfterSeconds   int              `json:"stale_after_seconds"`
	IdleSessionCount    int              `json:"idle_session_count"`
	Agents              []Agent          `json:"agents"`
	Tasks               []Task           `json:"tasks"`
	Sessions            []Session        `json:"sessions"`
	PendingWorkRequests []WorkRequest    `json:"pending_work_requests"`
	Rollcalls           []Rollcall       `json:"rollcalls"`
	Scheduler           *Scheduler       `json:"scheduler,omitempty"`
}

// Capture reads the shared board without changing it and builds a monitoring snapshot.
func Capture(b *board.Board, now time.Time, staleAfter time.Duration) (Snapshot, error) {
	cards := agents.Cards()
	raw, pool, err := b.SnapshotWithPool(agents.Families(cards))
	if err != nil {
		return Snapshot{}, err
	}
	raw.Roles, err = b.AgentRoles()
	if err != nil {
		return Snapshot{}, err
	}
	out := Build(raw, cards, now, staleAfter)
	out.Pool = pool
	return out, nil
}

// Build converts board and registry data into the public monitoring DTO.
func Build(raw board.Snapshot, cards []agents.Card, now time.Time, staleAfter time.Duration) Snapshot {
	if staleAfter <= 0 {
		staleAfter = DefaultStaleAfter
	}
	now = now.UTC()
	out := Snapshot{
		GeneratedAt:         now.Format(time.RFC3339Nano),
		StaleAfterSeconds:   int(staleAfter / time.Second),
		Agents:              make([]Agent, 0, len(cards)),
		Tasks:               make([]Task, 0, min(len(raw.Tasks), taskLimit)),
		Sessions:            make([]Session, 0, min(len(raw.Sessions), sessionLimit)),
		PendingWorkRequests: buildPendingWorkRequests(raw.WorkRequests, now),
		Rollcalls:           buildRollcalls(raw.Rollcalls, now),
	}

	tasks := append([]board.Task(nil), raw.Tasks...)
	sort.Slice(tasks, func(i, j int) bool {
		if tasks[i].UpdatedAt != tasks[j].UpdatedAt {
			return tasks[i].UpdatedAt > tasks[j].UpdatedAt
		}
		return tasks[i].TaskID < tasks[j].TaskID
	})
	for _, task := range tasks {
		if len(out.Tasks) >= taskLimit {
			break
		}
		baseCommit := ""
		if task.Worktree != nil {
			baseCommit = task.Worktree.BaseCommit
		}
		item := Task{
			BaseCommit: baseCommit,
			GroupID:    task.GroupID,
			TaskID:     task.TaskID,
			State:      task.State,
			Creator:    task.Creator,
			Assignee:   task.Assignee,
			CreatedAt:  formatSeconds(task.CreatedAt),
			UpdatedAt:  formatSeconds(task.UpdatedAt),
		}
		applyQueueMetadata(&item, task.Queue)
		out.Tasks = append(out.Tasks, item)
	}

	sessions := append([]board.NamedSession(nil), raw.Sessions...)
	sort.Slice(sessions, func(i, j int) bool {
		if sessions[i].UpdatedAt != sessions[j].UpdatedAt {
			return sessions[i].UpdatedAt > sessions[j].UpdatedAt
		}
		return sessions[i].Name < sessions[j].Name
	})
	for _, session := range sessions {
		if len(out.Sessions) >= sessionLimit {
			break
		}
		out.Sessions = append(out.Sessions, Session{
			Name:      session.Name,
			Agent:     session.Agent,
			Mode:      session.Mode,
			Model:     session.Model,
			Closed:    session.Closed,
			CreatedAt: formatSeconds(session.CreatedAt),
			UpdatedAt: formatSeconds(session.UpdatedAt),
		})
	}

	out.Scheduler = buildScheduler(raw.Scheduler)
	var coordinator *board.CoordinatorLease
	if raw.Coordinator != nil {
		lease := *raw.Coordinator
		lease.ActiveAgents = append([]string(nil), raw.Coordinator.ActiveAgents...)
		coordinator = &lease
		deputy := ""
		if raw.Policy != nil {
			deputy = raw.Policy.Deputy
		}
		out.Coordinator = &Coordinator{
			Status:          board.CoordinatorStatus(&lease, now),
			Leader:          lease.Leader,
			Term:            lease.Term,
			LeaseUntil:      formatSeconds(lease.LeaseUntil),
			UpdatedAt:       formatSeconds(lease.UpdatedAt),
			LastHeartbeat:   formatSeconds(lease.LastHeartbeat),
			AssignedBy:      lease.AssignedBy,
			Revoked:         lease.Revoked,
			Deputy:          deputy,
			ActiveAgents:    append([]string{}, lease.ActiveAgents...),
			CapableOverride: lease.CapableOverride,
		}
	} else {
		out.Coordinator = &Coordinator{
			Status:       "vacant",
			ActiveAgents: []string{},
		}
	}

	for _, card := range cards {
		agent := buildAgent(card, tasks, sessions, coordinator, now, staleAfter)
		role := raw.Roles[card.ID]
		agent.Role, agent.RoleUpdatedAt = role.Role, role.UpdatedAt
		out.Agents = append(out.Agents, agent)
	}
	sort.Slice(out.Agents, func(i, j int) bool {
		if out.Agents[i].IsCoordinator != out.Agents[j].IsCoordinator {
			return out.Agents[i].IsCoordinator
		}
		left, right := agentOrder(out.Agents[i].State), agentOrder(out.Agents[j].State)
		if left != right {
			return left < right
		}
		return out.Agents[i].ID < out.Agents[j].ID
	})
	out.IdleSessionCount = countIdleSessions(out.Agents, sessions, tasks, now, staleAfter)
	return out
}

func formatSeconds(value float64) string {
	if value <= 0 {
		return ""
	}
	return secondsTime(value).UTC().Format(time.RFC3339Nano)
}

func secondsTime(value float64) time.Time {
	seconds := int64(value)
	nanos := int64((value - float64(seconds)) * 1e9)
	return time.Unix(seconds, nanos)
}

// NormalizeState keeps client-side labels predictable when a board has custom states.
func NormalizeState(state string) string {
	return strings.ToLower(strings.TrimSpace(state))
}
