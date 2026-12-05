package dispatch

import (
	"fmt"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/notify"
)

const staleAvailabilityAge = 24 * time.Hour

// CheckCoordinatorAbsence 는 현 지휘자의 마지막 heartbeat 이후 coordinator_absent_after(기본 180s)가
// 지났는지 검사해 박탈(revoked: absent)·자동 승계·공지를 수행한다(#105).
func (d *Dispatcher) CheckCoordinatorAbsence(now time.Time) (board.AbsenceResult, error) {
	cfg, err := loadJobsConfig()
	if err != nil {
		return board.AbsenceResult{}, err
	}
	absentAfter, err := cfg.coordinatorAbsentAfter()
	if err != nil {
		return board.AbsenceResult{}, err
	}
	eligible := d.coordinatorEligibility(now)
	res, err := d.Board.EnforceAbsenceAndSucceed(now, absentAfter, board.DefaultLeaseTTL, eligible, cfg.CoordinatorSuccession)
	if err != nil || !res.Revoked {
		return res, err
	}
	d.announceAbsenceResult(res, absentAfter)
	return res, nil
}

func (d *Dispatcher) revokeIfAbsentOnly(now time.Time, cfg jobsConfig) (board.AbsenceResult, error) {
	absentAfter, err := cfg.coordinatorAbsentAfter()
	if err != nil {
		return board.AbsenceResult{}, err
	}
	res, err := d.Board.RevokeIfAbsent(now, absentAfter)
	if err != nil || !res.Revoked {
		return res, err
	}
	msg := fmt.Sprintf("지휘자 부재 박탈(revoked: absent): 전임 %s(term %d, %s 무응답). 복귀한 전임 지휘자는 handoff 또는 운영자 assign 으로만 복귀할 수 있습니다.", res.AbsentLeader, res.AbsentTerm, absentAfter)
	d.broadcastCoordinatorNotice(agents.User, msg, true)
	return res, nil
}

func (d *Dispatcher) announceAbsenceResult(res board.AbsenceResult, absentAfter time.Duration) {
	if res.Succeeded && res.NewLease != nil {
		sourceLabel := "승인 승계 목록"
		if res.SuccessionSource == "deputy" {
			sourceLabel = "지정 부지휘자"
		}
		msg := fmt.Sprintf(
			"지휘자 부재 박탈 및 자동 승계(revoked: absent): 전임 %s(term %d, %s 무응답) → 신임 %s(term %d, 경로: %s). 복귀한 전임 지휘자는 handoff 또는 운영자 assign 으로만 복귀할 수 있습니다.",
			res.AbsentLeader, res.AbsentTerm, absentAfter, res.NewLease.Leader, res.NewLease.Term, sourceLabel,
		)
		d.broadcastCoordinatorNotice(agents.User, msg, true)
		return
	}
	msg := fmt.Sprintf(
		"지휘자 부재 박탈 및 공석(revoked: absent): 전임 %s(term %d, %s 무응답). 승계 자격을 충족하는 지정 부지휘자·승인 우선순위 후보가 없어 공석입니다. 운영자 지정(coord assign --by user)이 필요합니다. 실행 중인 작업은 계속 진행됩니다.",
		res.AbsentLeader, res.AbsentTerm, absentAfter,
	)
	d.broadcastCoordinatorNotice(agents.User, msg, true)
	d.sendJobNotify(nil, notify.Event{
		Agent:   res.AbsentLeader,
		State:   notify.StateInputRequired,
		Cwd:     d.DefaultCwd,
		Summary: msg,
	})
}

func (d *Dispatcher) broadcastCoordinatorNotice(from, content string, includeUser bool) {
	if strings.TrimSpace(content) == "" {
		return
	}
	if from == "" {
		from = agents.User
	}
	recipients := agents.IDs()
	if includeUser {
		recipients = append(recipients, agents.User)
	}
	taskID := ""
	for _, to := range recipients {
		msg, err := d.Board.SendMessage(from, to, content, "sync", taskID)
		if err == nil && taskID == "" {
			taskID = msg.TaskID
		}
	}
}

func (d *Dispatcher) coordinatorEligibility(now time.Time) map[string]board.AgentEligibility {
	cards := agents.Cards()
	heartbeats, _ := d.Board.GetCoordinatorHeartbeats()
	out := make(map[string]board.AgentEligibility, len(cards))
	for _, card := range cards {
		avail := effectiveCardAvailability(card, heartbeats[card.ID], now)
		onCooldown := d.Board.CooldownUntil(card.ID) > 0
		out[card.ID] = board.AgentEligibility{
			Registered:         true,
			Available:          avail == "available" && !onCooldown,
			CoordinatorCapable: card.CoordinatorCapable,
		}
	}
	return out
}

func effectiveCardAvailability(card agents.Card, hb board.AgentHeartbeat, now time.Time) string {
	cardUpdated := parseRFC3339Time(card.AvailabilityUpdatedAt)
	if hb.UpdatedAt > 0 && hb.Availability != "" {
		hbTime := unixSecondsTime(hb.UpdatedAt)
		if now.Sub(hbTime) <= staleAvailabilityAge && (cardUpdated.IsZero() || !hbTime.Before(cardUpdated)) {
			return agents.NormalizeAvailability(hb.Availability)
		}
	}
	if !cardUpdated.IsZero() && now.Sub(cardUpdated) > staleAvailabilityAge {
		return "unknown"
	}
	return agents.NormalizeAvailability(card.Availability)
}

func parseRFC3339Time(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return ts
	}
	ts, _ := time.Parse(time.RFC3339, raw)
	return ts
}

func unixSecondsTime(sec float64) time.Time {
	whole := int64(sec)
	nanos := int64((sec - float64(whole)) * 1e9)
	return time.Unix(whole, nanos)
}

func validateRegisteredAgent(id string) error {
	if _, ok := agents.Find(id); !ok {
		return fmt.Errorf("등록되지 않은 에이전트 %q", id)
	}
	return nil
}

func validateAvailabilityInput(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	norm := agents.NormalizeAvailability(trimmed)
	if norm != trimmed {
		return "", fmt.Errorf("a2a_coordinator_lease: availability 는 available|limited|unavailable|unknown 중 하나여야 합니다: %q", raw)
	}
	return norm, nil
}
