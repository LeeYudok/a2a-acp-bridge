// Package board 는 에이전트가 함께 쓰는 파일 기반 A2A 보드(태스크·메시지·명명 세션)와 지휘권 리스를 관리한다.
// 보드와 coord.json은 파일별 뮤텍스·OS 락을 잡고, 임시 파일 교체로 원자 저장한다.
package board

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/LeeYudok/dok3orchestrator/internal/datadir"
)

// ErrTaskNotFound 는 요청한 task_id 가 보드에 없을 때 반환한다
var ErrTaskNotFound = errors.New("태스크를 찾을 수 없음")

// ErrSessionNotFound 는 요청한 세션 이름 또는 ID가 없을 때 반환한다
var ErrSessionNotFound = errors.New("세션을 찾을 수 없음")

// Artifact 는 태스크 산출물 메타데이터다
type Artifact struct {
	Name string `json:"name"`
	Path string `json:"path,omitempty"`
}

// Message 는 에이전트 간 송수신 메시지다
type Message struct {
	MessageID string  `json:"message_id"`
	TaskID    string  `json:"task_id"`
	FromAgent string  `json:"from_agent"`
	ToAgent   string  `json:"to_agent"`
	Intent    string  `json:"intent"`
	Content   string  `json:"content"`
	ReadAt    float64 `json:"read_at,omitempty"`
	CreatedAt float64 `json:"created_at"`
	// ReplyTo 는 이 답이 응답하는 메시지 ID 다(#95)
	ReplyTo string `json:"reply_to,omitempty"`
	// Evidence 는 review·reply 의 근거 수준(present·weak·missing)이다(#95)
	Evidence string `json:"evidence,omitempty"`
	// ContractMissing 은 intent 별 필수 항목 가운데 빠진 것이다(#102)
	ContractMissing []string `json:"contract_missing,omitempty"`
	// Score 는 답의 4항목 채점 결과다(#102)
	Score *ReplyScore `json:"score,omitempty"`
	// Warnings 는 보낼 때 받은 계약 경고다. 보드에는 저장하지 않고 응답에만 싣는다
	Warnings []string `json:"warnings,omitempty"`
	// ToSession 은 대화형 세션(a2a_register_session)을 지정해 보낸 메시지의 대상 세션 ID 다(#91).
	// 있으면 수신은 세션 단위로 라우팅되고, 없으면 예전처럼 to_agent 로만 나뉜다.
	ToSession string `json:"to_session,omitempty"`
}

// Task 는 공유 A2A 작업 단위다
type Task struct {
	GroupID        string        `json:"group_id,omitempty"`
	Worktree       *TaskWorktree `json:"worktree,omitempty"`
	Job            *TaskJob      `json:"job,omitempty"`
	Queue          *TaskQueue    `json:"queue,omitempty"`
	TaskID         string        `json:"task_id"`
	Creator        string        `json:"creator"`
	CreatorSession string        `json:"creator_session,omitempty"`
	Assignee       string        `json:"assignee"`
	Title          string        `json:"title"`
	State          string        `json:"state"`
	SessionRef     string        `json:"session_ref"`
	Artifacts      []Artifact    `json:"artifacts"`
	Messages       []Message     `json:"messages,omitempty"`
	CreatedAt      float64       `json:"created_at"`
	UpdatedAt      float64       `json:"updated_at"`
}

// NamedSession 은 acpx 스타일의 이름 기반 영속 세션 레코드다
type NamedSession struct {
	Name      string  `json:"name"`
	Agent     string  `json:"agent"`
	SessionID string  `json:"session_id"`
	Cwd       string  `json:"cwd"`
	Mode      string  `json:"mode,omitempty"`
	Model     string  `json:"model,omitempty"`
	Closed    bool    `json:"closed,omitempty"`
	CreatedAt float64 `json:"created_at"`
	UpdatedAt float64 `json:"updated_at"`
}

type boardState struct {
	Groups       map[string]DelegationGroup `json:"groups,omitempty"`
	Tasks        []Task                     `json:"tasks"`
	Messages     []Message                  `json:"messages"`
	Sessions     []NamedSession             `json:"sessions"`
	WorkRequests []WorkRequest              `json:"work_requests,omitempty"`
	Rollcalls    []Rollcall                 `json:"rollcalls,omitempty"`
	ClaimPolicy  *ClaimPolicy               `json:"claim_policy,omitempty"`
	// AgentSessions 는 사용자가 열어 둔 대화형 에이전트 창이다(#91)
	AgentSessions []AgentSession `json:"agent_sessions,omitempty"`
	// Cooldowns 는 사용량 한도에 걸린 에이전트가 다시 쓰일 수 있는 시각(Unix 초)이다(#82)
	Cooldowns map[string]float64 `json:"cooldowns,omitempty"`
	// Scheduler 는 자동 배정 스케줄러(#108)의 최근 평가 상태다
	Scheduler *SchedulerState `json:"scheduler,omitempty"`
	// ReportedScopes 는 완료 보고를 마친 사용자 범위(scope -> Unix 초)다(#108)
	ReportedScopes map[string]float64 `json:"reported_scopes,omitempty"`

	// Coordinator 는 #20 이전 보드에 남은 리스를 읽기 위한 필드다. save 는 이 값을 쓰지 않는다.
	Coordinator *CoordinatorLease `json:"coordinator,omitempty"`
}

// Board 는 파일 기반 A2A 공유 태스크·메시지·세션 저장소다
type Board struct {
	mu      sync.Mutex
	coordMu sync.Mutex
	auditMu sync.Mutex
	path    string
}

// DefaultPath 는 기본 보드 저장 경로를 반환한다. A2A_BRIDGE_STORE 가 있으면 그 값을 쓴다
func DefaultPath() (string, error) {
	if env := os.Getenv("A2A_BRIDGE_STORE"); env != "" {
		return env, nil
	}
	dir, err := datadir.Dir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("보드 디렉터리 생성 실패: %w", err)
	}
	return filepath.Join(dir, "a2a_board.json"), nil
}

// New 는 주어진 파일 경로를 쓰는 Board 를 만든다
func New(path string) *Board {
	return &Board{path: path}
}

func upsertTaskInState(st *boardState, creator, assignee, title, state, taskID, sessionRef string, now float64) (Task, error) {
	var err error
	if taskID == "" {
		if taskID, err = newID("task"); err != nil {
			return Task{}, err
		}
	}
	for i := range st.Tasks {
		if st.Tasks[i].TaskID != taskID {
			continue
		}
		if state != "" {
			st.Tasks[i].State = state
			if j := st.Tasks[i].Job; j != nil && terminalState(state) {
				j.Phase = JobDone
			}
		}
		if sessionRef != "" {
			st.Tasks[i].SessionRef = sessionRef
		}
		st.Tasks[i].UpdatedAt = now
		return attachMessages(st.Tasks[i], st.Messages), nil
	}
	if title == "" {
		title = taskID
	}
	if state == "" {
		state = "submitted"
	}
	created := Task{
		TaskID: taskID, Creator: creator, Assignee: assignee,
		Title: truncateRunes(title, 60), State: state, SessionRef: sessionRef,
		Artifacts: []Artifact{}, CreatedAt: now, UpdatedAt: now,
	}
	st.Tasks = append(st.Tasks, created)
	return attachMessages(created, st.Messages), nil
}

// UpsertTask 는 태스크를 생성하거나 상태를 갱신한다
func (b *Board) UpsertTask(creator, assignee, title, state, taskID, sessionRef string) (Task, error) {
	var out Task
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		t, err := upsertTaskInState(&st, creator, assignee, title, state, taskID, sessionRef, nowSeconds())
		if err != nil {
			return err
		}
		if err := b.save(st); err != nil {
			return err
		}
		out = t
		return nil
	})
	return out, err
}

// SendMessage 는 공유 보드에 새 메시지를 기록하고 관련 태스크를 함께 갱신한다
func (b *Board) SendMessage(fromAgent, toAgent, content, intent, taskID string) (Message, error) {
	return b.SendMessageContext(context.Background(), fromAgent, toAgent, content, intent, taskID)
}

// SendMessageContext checks cancellation before committing the message and task change.
func (b *Board) SendMessageContext(ctx context.Context, fromAgent, toAgent, content, intent, taskID string) (Message, error) {
	state := "submitted"
	if intent == "reply" {
		state = "working"
	}
	if intent == "" {
		intent = "delegate"
	}
	return b.recordMessage(ctx, fromAgent, toAgent, content, intent, taskID, state, "")
}

// CompleteDelegation records the reply and releases capacity in the same transaction.
func (b *Board) CompleteDelegation(from, to, content, taskID, session string) (Message, error) {
	return b.recordMessage(context.Background(), from, to, content, "reply", taskID, "completed", session)
}

func (b *Board) recordMessage(ctx context.Context, fromAgent, toAgent, content, intent, taskID, state, session string) (Message, error) {
	messageID := requestedMessageID(ctx)
	var msg Message
	err := b.withLock(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		st, err := b.load()
		if err != nil {
			return err
		}
		if messageID != "" {
			for _, previous := range st.Messages {
				if previous.MessageID == messageID {
					msg = previous
					return nil
				}
			}
		}
		toSession := ""
		if intent == "reply" && taskID != "" {
			if i := findTask(st.Tasks, taskID); i >= 0 {
				toSession = st.Tasks[i].CreatorSession
			}
		}
		msg, err = addMessageReply(&st, fromAgent, toAgent, content, intent, taskID, state, session, "", toSession, MessageContract())
		if err != nil {
			return err
		}
		if messageID != "" {
			msg.MessageID = messageID
			st.Messages[len(st.Messages)-1] = msg
		}
		return b.saveContext(ctx, st)
	})
	return msg, err
}

func addMessage(st *boardState, from, to, content, intent, taskID, state, session string) (Message, error) {
	return addMessageReply(st, from, to, content, intent, taskID, state, session, "", "", MessageContract())
}

func addMessageReply(st *boardState, from, to, content, intent, taskID, state, session, replyTo, toSession, mode string) (Message, error) {
	now := nowSeconds()
	// 끝난 작업에 남기는 메시지는 상태를 되돌리지 않는다. 상태는 a2a_task_status·작업 실행기만 바꾼다(#116)
	if i := findTask(st.Tasks, taskID); i >= 0 && terminalState(st.Tasks[i].State) && !terminalState(state) {
		state = ""
	}
	task, err := upsertTaskInState(st, from, to, content, state, taskID, session, now)
	if err != nil {
		return Message{}, err
	}
	id, err := newID("msg")
	if err != nil {
		return Message{}, err
	}
	msg := Message{
		MessageID: id, TaskID: task.TaskID, FromAgent: from, ToAgent: to,
		Intent: intent, Content: content, CreatedAt: now, ReplyTo: replyTo, ToSession: toSession,
	}
	annotateMessage(st, &msg, mode)
	st.Messages = append(st.Messages, msg)
	syncAssignmentOnMessage(st, msg)
	return msg, nil
}
