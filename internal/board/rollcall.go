package board

import (
	"errors"
	"fmt"
	"time"
)

// 점호(roll call) 및 진척 확인 상태·기본 시간 상수다(#112).
const (
	RollcallKindRollcall      = "rollcall"
	RollcallKindProgressCheck = "progress_check"

	RollcallPending      = "pending"
	RollcallResponded    = "responded"
	RollcallUnresponsive = "unresponsive"

	DefaultRollcallTimeout    = 3 * time.Minute
	DefaultRollcallInterval   = 5 * time.Minute
	DefaultProgressCheckAfter = 10 * time.Minute
)

// ErrRollcallNotFound 는 요청한 점호 ID 를 찾지 못했을 때 반환한다.
var ErrRollcallNotFound = errors.New("점호 기록을 찾을 수 없음")

// RollcallTargetSpec 는 점호 시작 시 지정하는 대상 하나다.
type RollcallTargetSpec struct {
	Agent        string
	Session      string
	TaskID       string // progress_check 는 기존 working task_id 에 질의한다
	Availability string // Agent Card 의 availability 값(상태 어긋남 대조용)
}

// RollcallTarget 는 점호 대상별 보드 상태·보고 상태·불일치 대조 결과다(#112).
type RollcallTarget struct {
	Agent             string   `json:"agent"`
	Session           string   `json:"session,omitempty"`
	MessageID         string   `json:"message_id"`
	TaskID            string   `json:"task_id"`
	Status            string   `json:"status"`
	BoardState        string   `json:"board_state,omitempty"`
	BoardTaskID       string   `json:"board_task_id,omitempty"`
	BoardPhase        string   `json:"board_phase,omitempty"`
	BoardUpdatedAt    float64  `json:"board_updated_at,omitempty"`
	CardAvailability  string   `json:"card_availability,omitempty"`
	ReportedState     string   `json:"reported_state,omitempty"`
	CurrentWork       string   `json:"current_work,omitempty"`
	Blocker           string   `json:"blocker,omitempty"`
	RemainingQuota    string   `json:"remaining_quota,omitempty"`
	PendingItems      []string `json:"pending_items,omitempty"`
	Evidence          string   `json:"evidence,omitempty"`
	ReplyMessageID    string   `json:"reply_message_id,omitempty"`
	RespondedAt       float64  `json:"responded_at,omitempty"`
	UnresponsiveAt    float64  `json:"unresponsive_at,omitempty"`
	Mismatch          bool     `json:"mismatch,omitempty"`
	MismatchReason    string   `json:"mismatch_reason,omitempty"`
	AvailabilityDrift bool     `json:"availability_drift,omitempty"`
	RecommendedAction string   `json:"recommended_action,omitempty"`
}

// Rollcall 은 지휘자의 점호 또는 장기 작업 진척 확인 회차다(#112).
type Rollcall struct {
	RollcallID string           `json:"rollcall_id"`
	Kind       string           `json:"kind"`
	Initiator  string           `json:"initiator"`
	CreatedAt  float64          `json:"created_at"`
	DeadlineAt float64          `json:"deadline_at"`
	Targets    []RollcallTarget `json:"targets"`
}

// StartRollcall 은 대상 세션들에 점호 또는 진척 확인 메시지를 보내고 보드에 회차를 기록한다(#112).
func (b *Board) StartRollcall(initiator, kind string, specs []RollcallTargetSpec, timeout time.Duration, promptFn func(RollcallTargetSpec) string) (Rollcall, []Message, error) {
	if kind == "" {
		kind = RollcallKindRollcall
	}
	if timeout <= 0 {
		timeout = DefaultRollcallTimeout
	}
	intent := IntentRollcall
	if kind == RollcallKindProgressCheck {
		intent = IntentProgressCheck
	}
	var outRC Rollcall
	var outMsgs []Message
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		id, err := newID("rc")
		if err != nil {
			return err
		}
		now := nowSeconds()
		rc := Rollcall{
			RollcallID: id, Kind: kind, Initiator: initiator,
			CreatedAt: now, DeadlineAt: now + timeout.Seconds(),
			Targets: make([]RollcallTarget, 0, len(specs)),
		}
		for _, spec := range specs {
			prompt := ""
			if promptFn != nil {
				prompt = promptFn(spec)
			}
			var prevUpdated float64
			if kind == RollcallKindProgressCheck && spec.TaskID != "" {
				if idx := findTask(st.Tasks, spec.TaskID); idx >= 0 {
					prevUpdated = st.Tasks[idx].UpdatedAt
				}
			}
			msg, err := addMessageReply(&st, initiator, spec.Agent, prompt, intent, spec.TaskID, "", spec.Session, "", "", MessageContract())
			if err != nil {
				return err
			}
			if prevUpdated > 0 {
				if idx := findTask(st.Tasks, spec.TaskID); idx >= 0 {
					st.Tasks[idx].UpdatedAt = prevUpdated
				}
			}
			bState, bTaskID, bPhase, bUpdated := snapshotTargetBoardState(st.Tasks, spec)
			rc.Targets = append(rc.Targets, RollcallTarget{
				Agent: spec.Agent, Session: spec.Session,
				MessageID: msg.MessageID, TaskID: msg.TaskID, Status: RollcallPending,
				BoardState: bState, BoardTaskID: bTaskID, BoardPhase: bPhase, BoardUpdatedAt: bUpdated,
				CardAvailability: spec.Availability,
			})
			outMsgs = append(outMsgs, msg)
		}
		st.Rollcalls = append(st.Rollcalls, rc)
		if err := b.save(st); err != nil {
			return err
		}
		outRC = rc
		return nil
	})
	return outRC, outMsgs, err
}

func snapshotTargetBoardState(tasks []Task, spec RollcallTargetSpec) (state, taskID, phase string, updated float64) {
	state = "idle"
	for i := len(tasks) - 1; i >= 0; i-- {
		t := tasks[i]
		if spec.TaskID != "" {
			if t.TaskID != spec.TaskID {
				continue
			}
			return t.State, t.TaskID, taskPhase(t), t.UpdatedAt
		}
		if t.Assignee != spec.Agent || t.State != "working" {
			continue
		}
		if spec.Session != "" && t.SessionRef != "" && t.SessionRef != spec.Session && (t.Job == nil || t.Job.SessionName != spec.Session) {
			continue
		}
		return t.State, t.TaskID, taskPhase(t), t.UpdatedAt
	}
	return state, "", "", 0
}

func taskPhase(t Task) string {
	if t.Job != nil {
		return t.Job.Phase
	}
	return ""
}

// ExpireRollcalls 는 마감(기본 3분)이 지난 미응답 점호 대상을 unresponsive 로 표시한다(#112).
func (b *Board) ExpireRollcalls(now time.Time) ([]Rollcall, error) {
	nowSec := float64(now.UnixNano()) / 1e9
	var updated []Rollcall
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		changed := false
		for i := range st.Rollcalls {
			rc := &st.Rollcalls[i]
			if nowSec < rc.DeadlineAt {
				continue
			}
			rcChanged := false
			for j := range rc.Targets {
				if rc.Targets[j].Status != RollcallPending {
					continue
				}
				rc.Targets[j].Status = RollcallUnresponsive
				rc.Targets[j].UnresponsiveAt = nowSec
				rcChanged = true
			}
			if rcChanged {
				updated = append(updated, *rc)
				changed = true
			}
		}
		if !changed {
			return nil
		}
		return b.save(st)
	})
	return updated, err
}

// StaleWorkingTasks 는 after 이상 보드 갱신이 없고 같은 주기 안에 진척 확인을 받지 않은 working 작업을 돌려준다(#112).
func (b *Board) StaleWorkingTasks(now time.Time, after time.Duration) ([]Task, error) {
	if after <= 0 {
		after = DefaultProgressCheckAfter
	}
	cutoff := float64(now.UnixNano())/1e9 - after.Seconds()
	out := []Task{}
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		for _, t := range st.Tasks {
			if t.State != "working" || t.UpdatedAt > cutoff {
				continue
			}
			if recentlyProgressChecked(st.Rollcalls, t.TaskID, cutoff) {
				continue
			}
			out = append(out, t)
		}
		return nil
	})
	return out, err
}

func recentlyProgressChecked(rollcalls []Rollcall, taskID string, cutoff float64) bool {
	for i := len(rollcalls) - 1; i >= 0; i-- {
		rc := rollcalls[i]
		if rc.Kind != RollcallKindProgressCheck || rc.CreatedAt < cutoff {
			continue
		}
		for _, target := range rc.Targets {
			if target.TaskID == taskID || target.BoardTaskID == taskID {
				return true
			}
		}
	}
	return false
}

// GetRollcall 은 rollcallID 로 점호 기록을 찾는다. 비어 있으면 가장 최근 회차를 돌려준다.
func (b *Board) GetRollcall(rollcallID string) (Rollcall, error) {
	var out Rollcall
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		if rollcallID == "" {
			if len(st.Rollcalls) == 0 {
				return ErrRollcallNotFound
			}
			out = st.Rollcalls[len(st.Rollcalls)-1]
			return nil
		}
		for i := len(st.Rollcalls) - 1; i >= 0; i-- {
			if st.Rollcalls[i].RollcallID == rollcallID {
				out = st.Rollcalls[i]
				return nil
			}
		}
		return fmt.Errorf("%s: %w", rollcallID, ErrRollcallNotFound)
	})
	return out, err
}

// ListRollcalls 는 최근 점호 기록을 최신 순으로 돌려준다.
func (b *Board) ListRollcalls(limit int) ([]Rollcall, error) {
	out := []Rollcall{}
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		for i := len(st.Rollcalls) - 1; i >= 0; i-- {
			out = append(out, st.Rollcalls[i])
			if limit > 0 && len(out) >= limit {
				break
			}
		}
		return nil
	})
	return out, err
}
