package cli

import "github.com/LeeYudok/dok3orchestrator/internal/board"

func diffWorkRequests(prev, cur []board.WorkRequest, agent string, all bool) []watchEvent {
	var out []watchEvent
	prevByID := make(map[string]board.WorkRequest, len(prev))
	for _, wr := range prev {
		prevByID[wr.RequestID] = wr
	}
	for _, wr := range cur {
		if !all && wr.FromAgent != agent && wr.ToAgent != agent {
			continue
		}
		old, seen := prevByID[wr.RequestID]
		if !seen {
			cp := wr
			out = append(out, watchEvent{
				Type: "work_request", Op: "new",
				MessageID: wr.MessageID, FromAgent: wr.FromAgent, ToAgent: wr.ToAgent,
				TaskID: wr.TaskID, State: wr.Status, WorkRequest: &cp,
			})
			continue
		}
		if old.Status != wr.Status {
			cp := wr
			out = append(out, watchEvent{
				Type: "work_request", Op: wr.Status,
				MessageID: wr.MessageID, FromAgent: wr.FromAgent, ToAgent: wr.ToAgent,
				TaskID: wr.TaskID, State: wr.Status, WorkRequest: &cp,
			})
		}
	}
	return out
}

func diffRollcalls(prev, cur []board.Rollcall, agent string, all bool) []watchEvent {
	var out []watchEvent
	prevByID := make(map[string]board.Rollcall, len(prev))
	for _, rc := range prev {
		prevByID[rc.RollcallID] = rc
	}
	for _, rc := range cur {
		old, seen := prevByID[rc.RollcallID]
		if !seen {
			if !all && !rollcallRelevant(rc, agent) {
				continue
			}
			cp := rc
			out = append(out, watchEvent{
				Type: "rollcall", Op: "new",
				FromAgent: rc.Initiator, State: rc.Kind, Rollcall: &cp,
			})
			continue
		}
		out = append(out, diffRollcallTargets(old, rc, agent, all)...)
	}
	return out
}

func diffRollcallTargets(old, cur board.Rollcall, agent string, all bool) []watchEvent {
	var out []watchEvent
	oldTargets := make(map[string]board.RollcallTarget, len(old.Targets))
	for _, t := range old.Targets {
		oldTargets[t.MessageID] = t
	}
	for _, t := range cur.Targets {
		if !all && cur.Initiator != agent && t.Agent != agent {
			continue
		}
		prev, seen := oldTargets[t.MessageID]
		if !seen || prev.Status == t.Status {
			continue
		}
		op := "response"
		if t.Status == board.RollcallUnresponsive {
			op = "unresponsive"
		} else if t.Mismatch {
			op = "mismatch"
		}
		cp := cur
		out = append(out, watchEvent{
			Type: "rollcall", Op: op,
			MessageID: t.MessageID, FromAgent: cur.Initiator, ToAgent: t.Agent,
			TaskID: t.TaskID, State: t.Status, Content: t.MismatchReason, Rollcall: &cp,
		})
	}
	return out
}

func rollcallRelevant(rc board.Rollcall, agent string) bool {
	if rc.Initiator == agent {
		return true
	}
	for _, t := range rc.Targets {
		if t.Agent == agent {
			return true
		}
	}
	return false
}
