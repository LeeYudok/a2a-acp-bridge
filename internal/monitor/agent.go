package monitor

import (
	"time"

	"github.com/LeeYudok/dok3-orchestrator/internal/agents"
	"github.com/LeeYudok/dok3-orchestrator/internal/board"
)

func buildAgent(card agents.Card, tasks []board.Task, sessions []board.NamedSession, coordinator *board.CoordinatorLease, now time.Time, staleAfter time.Duration) Agent {
	out := Agent{
		ID:                    card.ID,
		Family:                card.Family,
		Model:                 card.Model,
		Icon:                  card.Icon,
		Name:                  card.Name,
		Version:               card.Version,
		Availability:          agents.NormalizeAvailability(card.Availability),
		ResumeAt:              card.ResumeAt,
		StatusReason:          card.StatusReason,
		AvailabilityUpdatedAt: card.AvailabilityUpdatedAt,
		CoordinatorCapable:    card.CoordinatorCapable,
		State:                 "idle",
		IsCoordinator:         coordinator != nil && coordinator.Leader == card.ID && board.CoordinatorStatus(coordinator, now) == "active",
	}
	var latest *board.Task
	var current *board.Task
	stateRank := 0
	for i := range tasks {
		task := &tasks[i]
		if task.Assignee != card.ID {
			continue
		}
		if latest == nil {
			latest = task
		}
		state := NormalizeState(task.State)
		age := now.Sub(secondsTime(task.UpdatedAt))
		rank := 0
		switch state {
		case "working":
			if age > staleAfter {
				state = "stale"
				rank = 3
			} else {
				rank = 4
			}
		case "failed":
			if age <= staleAfter {
				rank = 2
			}
		case "submitted", "input-required":
			rank = 1
		}
		if rank > stateRank {
			stateRank = rank
			current = task
		}
	}
	if latest != nil {
		out.LastActivityAt = formatSeconds(latest.UpdatedAt)
	}
	if current != nil {
		age := now.Sub(secondsTime(current.UpdatedAt))
		out.State = NormalizeState(current.State)
		if out.State == "working" && age > staleAfter {
			out.State = "stale"
		} else if out.State == "submitted" || out.State == "input-required" {
			out.State = "waiting"
		}
		out.CurrentTaskID = current.TaskID
		out.CurrentSession = sessionForTask(card.ID, current.SessionRef, sessions)
	}
	if out.CurrentSession == "" {
		for i := range sessions {
			if sessions[i].Agent == card.ID && !sessions[i].Closed {
				out.CurrentSession = sessions[i].Name
				break
			}
		}
	}
	if out.LastActivityAt == "" {
		for i := range sessions {
			if sessions[i].Agent != card.ID {
				continue
			}
			out.LastActivityAt = formatSeconds(sessions[i].UpdatedAt)
			break
		}
	}
	if coordinator != nil && coordinator.Leader == card.ID {
		out.LastCoordinatorAt = formatSeconds(coordinator.UpdatedAt)
	}
	return out
}

func sessionForTask(agentID, ref string, sessions []board.NamedSession) string {
	if ref == "" {
		return ""
	}
	for _, session := range sessions {
		if session.Agent != agentID {
			continue
		}
		if session.Name == ref || session.SessionID == ref {
			return session.Name
		}
	}
	return ""
}

func agentOrder(state string) int {
	switch state {
	case "working":
		return 0
	case "failed":
		return 1
	case "stale":
		return 2
	case "waiting":
		return 3
	default:
		return 4
	}
}
