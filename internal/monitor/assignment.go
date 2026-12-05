package monitor

import (
	"sort"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

const (
	workRequestLimit = 20
	rollcallLimit    = 10
)

// WorkRequest is the safe monitor view of a pending/unanswered pull work request (#112).
type WorkRequest struct {
	RequestID          string   `json:"request_id"`
	FromAgent          string   `json:"from_agent"`
	ToAgent            string   `json:"to_agent"`
	Session            string   `json:"session,omitempty"`
	Capabilities       []string `json:"capabilities,omitempty"`
	ActiveTasks        int      `json:"active_tasks"`
	HasPendingOriginal bool     `json:"has_pending_original,omitempty"`
	Status             string   `json:"status"`
	CreatedAt          string   `json:"created_at,omitempty"`
	DeadlineAt         string   `json:"deadline_at,omitempty"`
	UnansweredAt       string   `json:"unanswered_at,omitempty"`
	ClaimedIssue       string   `json:"claimed_issue,omitempty"`
}

// RollcallTarget is the safe monitor view of one rollcall target (#112).
type RollcallTarget struct {
	Agent             string `json:"agent"`
	Session           string `json:"session,omitempty"`
	Status            string `json:"status"`
	BoardState        string `json:"board_state,omitempty"`
	ReportedState     string `json:"reported_state,omitempty"`
	Mismatch          bool   `json:"mismatch,omitempty"`
	AvailabilityDrift bool   `json:"availability_drift,omitempty"`
	RecommendedAction string `json:"recommended_action,omitempty"`
	RespondedAt       string `json:"responded_at,omitempty"`
	UnresponsiveAt    string `json:"unresponsive_at,omitempty"`
}

// Rollcall is the safe monitor view of a rollcall or progress-check round (#112).
type Rollcall struct {
	RollcallID        string           `json:"rollcall_id"`
	Kind              string           `json:"kind"`
	Initiator         string           `json:"initiator"`
	CreatedAt         string           `json:"created_at,omitempty"`
	DeadlineAt        string           `json:"deadline_at,omitempty"`
	UnresponsiveCount int              `json:"unresponsive_count"`
	MismatchCount     int              `json:"mismatch_count"`
	Targets           []RollcallTarget `json:"targets"`
}

func countIdleSessions(agents []Agent, sessions []board.NamedSession, tasks []board.Task, now time.Time, staleAfter time.Duration) int {
	openByAgent := map[string]int{}
	idle := 0
	for _, s := range sessions {
		if s.Closed {
			continue
		}
		openByAgent[s.Agent]++
		if !isSessionBusy(s, tasks, now, staleAfter) {
			idle++
		}
	}
	for _, a := range agents {
		if openByAgent[a.ID] == 0 && a.State == "idle" {
			idle++
		}
	}
	return idle
}

func isSessionBusy(s board.NamedSession, tasks []board.Task, now time.Time, staleAfter time.Duration) bool {
	for _, t := range tasks {
		if t.Assignee != s.Agent || NormalizeState(t.State) != "working" {
			continue
		}
		if now.Sub(secondsTime(t.UpdatedAt)) > staleAfter {
			continue
		}
		if t.SessionRef == s.SessionID || t.SessionRef == s.Name || (t.Job != nil && t.Job.SessionName == s.Name) {
			return true
		}
	}
	return false
}

func buildPendingWorkRequests(raw []board.WorkRequest, now time.Time) []WorkRequest {
	nowSec := float64(now.UnixNano()) / 1e9
	copied := append([]board.WorkRequest(nil), raw...)
	sort.Slice(copied, func(i, j int) bool {
		if copied[i].CreatedAt != copied[j].CreatedAt {
			return copied[i].CreatedAt > copied[j].CreatedAt
		}
		return copied[i].RequestID < copied[j].RequestID
	})
	out := make([]WorkRequest, 0, min(len(copied), workRequestLimit))
	for _, wr := range copied {
		status := wr.Status
		unansweredAt := wr.UnansweredAt
		if status == board.WorkRequestPending && wr.DeadlineAt > 0 && nowSec >= wr.DeadlineAt {
			status = board.WorkRequestUnanswered
			if unansweredAt == 0 {
				unansweredAt = wr.DeadlineAt
			}
		}
		if status != board.WorkRequestPending && status != board.WorkRequestUnanswered {
			continue
		}
		out = append(out, WorkRequest{
			RequestID:          wr.RequestID,
			FromAgent:          wr.FromAgent,
			ToAgent:            wr.ToAgent,
			Session:            wr.Session,
			Capabilities:       append([]string(nil), wr.Capabilities...),
			ActiveTasks:        wr.ActiveTasks,
			HasPendingOriginal: wr.HasPendingOriginal,
			Status:             status,
			CreatedAt:          formatSeconds(wr.CreatedAt),
			DeadlineAt:         formatSeconds(wr.DeadlineAt),
			UnansweredAt:       formatSeconds(unansweredAt),
			ClaimedIssue:       wr.ClaimedIssue,
		})
		if len(out) >= workRequestLimit {
			break
		}
	}
	return out
}

func buildRollcalls(raw []board.Rollcall, now time.Time) []Rollcall {
	nowSec := float64(now.UnixNano()) / 1e9
	copied := append([]board.Rollcall(nil), raw...)
	sort.Slice(copied, func(i, j int) bool {
		if copied[i].CreatedAt != copied[j].CreatedAt {
			return copied[i].CreatedAt > copied[j].CreatedAt
		}
		return copied[i].RollcallID < copied[j].RollcallID
	})
	out := make([]Rollcall, 0, min(len(copied), rollcallLimit))
	for _, rc := range copied {
		if len(out) >= rollcallLimit {
			break
		}
		item := Rollcall{
			RollcallID: rc.RollcallID,
			Kind:       rc.Kind,
			Initiator:  rc.Initiator,
			CreatedAt:  formatSeconds(rc.CreatedAt),
			DeadlineAt: formatSeconds(rc.DeadlineAt),
			Targets:    make([]RollcallTarget, 0, len(rc.Targets)),
		}
		for _, t := range rc.Targets {
			status := t.Status
			unrespAt := t.UnresponsiveAt
			if status == board.RollcallPending && rc.DeadlineAt > 0 && nowSec >= rc.DeadlineAt {
				status = board.RollcallUnresponsive
				if unrespAt == 0 {
					unrespAt = rc.DeadlineAt
				}
			}
			if status == board.RollcallUnresponsive {
				item.UnresponsiveCount++
			}
			if t.Mismatch {
				item.MismatchCount++
			}
			item.Targets = append(item.Targets, RollcallTarget{
				Agent:             t.Agent,
				Session:           t.Session,
				Status:            status,
				BoardState:        t.BoardState,
				ReportedState:     t.ReportedState,
				Mismatch:          t.Mismatch,
				AvailabilityDrift: t.AvailabilityDrift,
				RecommendedAction: t.RecommendedAction,
				RespondedAt:       formatSeconds(t.RespondedAt),
				UnresponsiveAt:    formatSeconds(unrespAt),
			})
		}
		out = append(out, item)
	}
	return out
}
