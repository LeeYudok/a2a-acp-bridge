package board

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// 양방향 일 배정(#112) 메시지 의도와 작업 요청 상태 상수다.
const (
	IntentRequestWork   = "request_work"
	IntentRollcall      = "rollcall"
	IntentProgressCheck = "progress_check"

	WorkRequestPending     = "pending"
	WorkRequestAnswered    = "answered"
	WorkRequestUnanswered  = "unanswered"
	WorkRequestSelfClaimed = "self_claimed"

	DefaultWorkResponseTimeout = 3 * time.Minute
	DefaultIdleThreshold       = 5 * time.Minute
)

// WorkRequest 는 놀고 있는 팀원 세션이 지휘자에게 일을 요청(pull)한 기록이다(#112).
type WorkRequest struct {
	RequestID          string   `json:"request_id"`
	MessageID          string   `json:"message_id"`
	TaskID             string   `json:"task_id"`
	FromAgent          string   `json:"from_agent"`
	ToAgent            string   `json:"to_agent"`
	Session            string   `json:"session,omitempty"`
	Capabilities       []string `json:"capabilities,omitempty"`
	RemainingQuota     string   `json:"remaining_quota,omitempty"`
	ActiveTasks        int      `json:"active_tasks"`
	PendingItems       []string `json:"pending_items,omitempty"`
	HasPendingOriginal bool     `json:"has_pending_original,omitempty"`
	Status             string   `json:"status"`
	CreatedAt          float64  `json:"created_at"`
	DeadlineAt         float64  `json:"deadline_at"`
	AnsweredAt         float64  `json:"answered_at,omitempty"`
	UnansweredAt       float64  `json:"unanswered_at,omitempty"`
	EscalatedAt        float64  `json:"escalated_at,omitempty"`
	ReplyMessageID     string   `json:"reply_message_id,omitempty"`
	Resolution         string   `json:"resolution,omitempty"`
	ClaimedIssue       string   `json:"claimed_issue,omitempty"`
}

// RecordWorkRequest 는 일 요청 메시지와 추적 레코드를 한 보드 트랜잭션에 기록한다(#112).
// ActiveTasks 가 음수면 보드의 현재 진행 중 작업 수를 자동으로 세고, 원래 작업의 미완 항목도 함께 찾는다.
func (b *Board) RecordWorkRequest(ctx context.Context, req WorkRequest, note string, responseTimeout time.Duration) (WorkRequest, Message, error) {
	if err := ctx.Err(); err != nil {
		return WorkRequest{}, Message{}, err
	}
	if responseTimeout <= 0 {
		responseTimeout = DefaultWorkResponseTimeout
	}
	var outReq WorkRequest
	var outMsg Message
	messageID := requestedMessageID(ctx)
	mode := MessageContract()
	err := b.withLock(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		st, err := b.load()
		if err != nil {
			return err
		}
		if previous, ok := findMessage(st.Messages, messageID); ok {
			outMsg = previous
			if existing, ok := findWorkRequestByMessage(st.WorkRequests, previous.MessageID); ok {
				outReq = existing
				return nil
			}
		}
		prepared := prepareWorkRequest(&st, req)
		content := FormatWorkRequestContent(prepared, note)
		msg, err := addMessageReply(&st, prepared.FromAgent, prepared.ToAgent, content, IntentRequestWork, prepared.TaskID, "submitted", prepared.Session, "", "", mode)
		if err != nil {
			return err
		}
		if messageID != "" {
			msg.MessageID = messageID
			st.Messages[len(st.Messages)-1] = msg
		}
		recorded, err := upsertWorkRequestForMessage(&st, prepared, msg, responseTimeout)
		if err != nil {
			return err
		}
		if err := b.saveContext(ctx, st); err != nil {
			return err
		}
		outReq, outMsg = recorded, msg
		return nil
	})
	return outReq, outMsg, err
}

func prepareWorkRequest(st *boardState, req WorkRequest) WorkRequest {
	req.Capabilities = cleanStringList(req.Capabilities)
	if len(req.Capabilities) == 0 {
		req.Capabilities = []string{"구현", "리뷰", "조사"}
	}
	if req.ActiveTasks < 0 {
		req.ActiveTasks = countActiveTasks(st.Tasks, req.FromAgent)
	}
	detected := DetectPendingOriginalItems(st.Tasks, st.Messages, req.FromAgent)
	req.PendingItems = mergeUniqueStrings(cleanStringList(req.PendingItems), detected)
	req.HasPendingOriginal = len(req.PendingItems) > 0
	req.RemainingQuota = strings.TrimSpace(req.RemainingQuota)
	if req.RemainingQuota == "" {
		req.RemainingQuota = "unknown"
	}
	return req
}

func upsertWorkRequestForMessage(st *boardState, req WorkRequest, msg Message, timeout time.Duration) (WorkRequest, error) {
	if timeout <= 0 {
		timeout = DefaultWorkResponseTimeout
	}
	for i := range st.WorkRequests {
		if st.WorkRequests[i].MessageID == msg.MessageID {
			wr := &st.WorkRequests[i]
			wr.Session = req.Session
			wr.Capabilities = req.Capabilities
			wr.RemainingQuota = req.RemainingQuota
			wr.ActiveTasks = req.ActiveTasks
			wr.PendingItems = req.PendingItems
			wr.HasPendingOriginal = len(req.PendingItems) > 0
			wr.DeadlineAt = msg.CreatedAt + timeout.Seconds()
			return *wr, nil
		}
	}
	id, err := newID("wreq")
	if err != nil {
		return WorkRequest{}, err
	}
	wr := WorkRequest{
		RequestID:          id,
		MessageID:          msg.MessageID,
		TaskID:             msg.TaskID,
		FromAgent:          msg.FromAgent,
		ToAgent:            msg.ToAgent,
		Session:            req.Session,
		Capabilities:       req.Capabilities,
		RemainingQuota:     req.RemainingQuota,
		ActiveTasks:        req.ActiveTasks,
		PendingItems:       req.PendingItems,
		HasPendingOriginal: len(req.PendingItems) > 0,
		Status:             WorkRequestPending,
		CreatedAt:          msg.CreatedAt,
		DeadlineAt:         msg.CreatedAt + timeout.Seconds(),
	}
	st.WorkRequests = append(st.WorkRequests, wr)
	return wr, nil
}

// ExpireWorkRequests 는 응답 제한 시간(기본 3분)이 지난 pending 일 요청을 unanswered 로 바꾼다(#112).
func (b *Board) ExpireWorkRequests(now time.Time) ([]WorkRequest, error) {
	nowSec := float64(now.UnixNano()) / 1e9
	var expired []WorkRequest
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		changed := false
		for i := range st.WorkRequests {
			wr := &st.WorkRequests[i]
			if wr.Status != WorkRequestPending || nowSec < wr.DeadlineAt {
				continue
			}
			wr.Status = WorkRequestUnanswered
			wr.UnansweredAt = nowSec
			expired = append(expired, *wr)
			changed = true
		}
		if !changed {
			return nil
		}
		return b.save(st)
	})
	return expired, err
}

// MarkWorkRequestEscalated 는 미응답 에스컬레이션 알림 시각을 기록한다.
func (b *Board) MarkWorkRequestEscalated(requestID string, now time.Time) error {
	nowSec := float64(now.UnixNano()) / 1e9
	return b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		for i := range st.WorkRequests {
			if st.WorkRequests[i].RequestID == requestID {
				st.WorkRequests[i].EscalatedAt = nowSec
				return b.save(st)
			}
		}
		return fmt.Errorf("%s: 일 요청을 찾을 수 없음", requestID)
	})
}

// ListWorkRequests 는 일 요청 목록을 최신 순으로 돌려준다. statusFilter 가 비면 전체를 돌려준다.
func (b *Board) ListWorkRequests(statusFilter string, limit int) ([]WorkRequest, error) {
	out := []WorkRequest{}
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		for i := len(st.WorkRequests) - 1; i >= 0; i-- {
			wr := st.WorkRequests[i]
			if statusFilter != "" && wr.Status != statusFilter {
				continue
			}
			out = append(out, wr)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
		return nil
	})
	return out, err
}

// syncAssignmentOnMessage 는 보드에 기록된 메시지로 일 요청·점호 상태를 함께 갱신한다.
func syncAssignmentOnMessage(st *boardState, msg Message) {
	if msg.Intent == IntentRequestWork {
		parsed := ParseWorkRequestContent(msg.Content)
		parsed.FromAgent, parsed.ToAgent, parsed.TaskID = msg.FromAgent, msg.ToAgent, msg.TaskID
		prepared := prepareWorkRequest(st, parsed)
		_, _ = upsertWorkRequestForMessage(st, prepared, msg, DefaultWorkResponseTimeout)
		return
	}
	resolveWorkRequestsOnReply(st, msg)
	resolveRollcallOnReply(st, msg)
}

func resolveWorkRequestsOnReply(st *boardState, msg Message) {
	for i := len(st.WorkRequests) - 1; i >= 0; i-- {
		wr := &st.WorkRequests[i]
		if wr.Status != WorkRequestPending && wr.Status != WorkRequestUnanswered {
			continue
		}
		matched := (msg.ReplyTo != "" && msg.ReplyTo == wr.MessageID) ||
			(msg.TaskID != "" && msg.TaskID == wr.TaskID && msg.ToAgent == wr.FromAgent && msg.FromAgent != wr.FromAgent)
		if !matched {
			continue
		}
		wr.Status = WorkRequestAnswered
		wr.AnsweredAt = msg.CreatedAt
		wr.ReplyMessageID = msg.MessageID
		wr.Resolution = classifyWorkReply(msg.Content)
		break
	}
}

func classifyWorkReply(content string) string {
	lower := strings.ToLower(content)
	switch {
	case strings.Contains(lower, "줄 일 없음") || strings.Contains(lower, "no work") || strings.Contains(lower, "할 일 없음"):
		return "no_work"
	case strings.Contains(lower, "원래") && (strings.Contains(lower, "먼저") || strings.Contains(lower, "우선")):
		return "finish_original"
	default:
		return "assigned"
	}
}

func countActiveTasks(tasks []Task, agentID string) int {
	n := 0
	for _, t := range tasks {
		if t.Assignee == agentID && t.State == "working" {
			n++
		}
	}
	return n
}

func findWorkRequestByMessage(list []WorkRequest, msgID string) (WorkRequest, bool) {
	for _, wr := range list {
		if wr.MessageID == msgID {
			return wr, true
		}
	}
	return WorkRequest{}, false
}
