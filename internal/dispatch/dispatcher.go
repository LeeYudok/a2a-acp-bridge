// Package dispatch 는 도구 이름을 받아 ACP 세션 풀·Codex 러너·공유 보드로 라우팅한다.
// MCP stdio 서버, A2A HTTP 서버, CLI 가 모두 이 Dispatcher 하나를 거친다.
package dispatch

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/acp"
	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/identity"
	"github.com/LeeYudok/dok3orchestrator/internal/notify"
)

// ErrUnknownTool 은 등록되지 않은 도구명이 들어왔을 때 반환한다
var ErrUnknownTool = errors.New("알 수 없는 도구")

// ErrNoPool 은 ACP 세션 풀 없이 AGY 위임·세션 제어를 호출했을 때 반환한다
var ErrNoPool = errors.New("ACP 세션 풀이 설정되지 않음")

// SlotSummary 는 실제 등록된 카드 계열별 여유 슬롯 요약이다(#97).
type SlotSummary = agents.SlotSummary

// ReceiveResponse 는 a2a_receive_messages 응답이다
type ReceiveResponse struct {
	AgentID   string          `json:"agent_id"`
	SessionID string          `json:"session_id,omitempty"`
	Count     int             `json:"count"`
	Total     int             `json:"total"`
	Truncated bool            `json:"truncated"`
	Messages  []board.Message `json:"messages"`
}

// TaskListResponse 는 a2a_task_status 전체 조회 응답이다
type TaskListResponse struct {
	Creator string           `json:"creator,omitempty"`
	Summary *TaskListSummary `json:"summary,omitempty"`
	Tasks   []board.Task     `json:"tasks"`
}

// Dispatcher 는 MCP·A2A·CLI 도구 호출을 처리하고 비동기 작업을 추적한다
type Dispatcher struct {
	Board      *board.Board
	Pool       *acp.SessionPool
	DefaultCwd string
	// Caller 는 요청에 from_agent 가 없을 때 쓰는 발신자 ID 다. 비어 있으면 user 로 기록한다.
	Caller string
	// CallerSession 은 요청에 from_session 이 없을 때 쓰는 발신자 대화형 세션 ID 다(#89).
	CallerSession string
	// PoolActor is configured by the host and never inferred from an MCP client name.
	PoolActor string
	// AsyncTimeout 은 async(--no-wait) 작업의 실행 시간 상한이다. 0 이면 상한이 없다(MCP 서버 기본).
	AsyncTimeout time.Duration
	// Notifier 는 알림 백엔드를 직접 주입할 때 쓴다. nil 이면 jobs.json 의 notify 설정으로 만든다.
	Notifier notify.Notifier
	// HandoffAcceptor 는 사전 인계 제안에 대한 후보 에이전트의 인수 의사를 확인한다(#106).
	// nil 이면 실행 가능하고 살아 있는 후보가 자동 인수한다.
	HandoffAcceptor func(ctx context.Context, offer HandoffOffer) (accepted bool, reason string)
	// IssueLister·IssueClaimer 는 미응답 시 자율 이슈 집기(#112)에서 GitHub 이슈를 조회·담당 지정한다.
	// nil 이면 gh CLI 를 실행한다. 테스트에서 주입해 외부 네트워크 없이 검증한다.
	IssueLister  func(ctx context.Context, cwd string) ([]board.OpenIssue, error)
	IssueClaimer func(ctx context.Context, cwd string, issueNumber int, agentID, branch string) error
	asyncWG      sync.WaitGroup
	notifyWG     sync.WaitGroup
	notifyMu     sync.Mutex
	notifyCtx    context.Context
	notifyCancel context.CancelFunc
	extraPoolsMu sync.Mutex
	extraPools   map[string]*acp.SessionPool
	watchMu      sync.Mutex
	watchStop    func()
	closing      atomic.Bool
	activeMu     sync.Mutex
	activeJobs   map[string]context.CancelFunc
}

var notifyWaitTimeout = 5 * time.Second

// Wait 는 비동기(--no-wait)로 큐잉된 모든 백그라운드 작업과 알림 전송이 끝날 때까지 기다린다
func (d *Dispatcher) Wait() {
	d.asyncWG.Wait()
	done := make(chan struct{})
	go func() {
		d.notifyWG.Wait()
		close(done)
	}()
	timer := time.NewTimer(notifyWaitTimeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		log.Printf("dok3orchestrator notify wait timed out after %s", notifyWaitTimeout)
	}
}

// Close 는 비동기 작업을 기다린 뒤 상주 ACP 워커를 모두 정리한다
func (d *Dispatcher) Close() {
	d.closing.Store(true)
	d.stopWatch() // 감시가 새 작업을 띄우지 않게 먼저 멈춘다
	d.Wait()
	d.cancelNotify()
	if d.Pool != nil {
		d.Pool.CloseAll()
	}
	d.extraPoolsMu.Lock()
	for _, p := range d.extraPools {
		p.CloseAll()
	}
	d.extraPools = nil
	d.extraPoolsMu.Unlock()
}

// caller 는 요청의 from_agent, Dispatcher.Caller, user 순으로 발신자를 정한다
func (d *Dispatcher) caller(args map[string]any) string {
	def := d.Caller
	if def == "" {
		def = agents.User
	}
	return strArg(args, "from_agent", def)
}

// callerSession 은 요청의 from_session, Dispatcher.CallerSession 순으로 발신 세션을 정한다(#89)
func (d *Dispatcher) callerSession(args map[string]any) string {
	return strArg(args, "from_session", d.CallerSession)
}

func (d *Dispatcher) pool() (*acp.SessionPool, error) {
	if d.Pool == nil {
		return nil, ErrNoPool
	}
	return d.Pool, nil
}

// CallTool 은 도구 이름과 인자 맵을 받아 실행 결과를 반환한다
func (d *Dispatcher) CallTool(ctx context.Context, name string, args map[string]any) (any, error) {
	if principal, authenticated := identity.FromContext(ctx); authenticated {
		return d.callAuthenticatedTool(ctx, principal, name, args)
	}
	return d.callTool(ctx, name, args)
}

func (d *Dispatcher) callTool(ctx context.Context, name string, args map[string]any) (any, error) {
	switch name {
	case "a2a_discover_agents":
		tasks, err := d.Board.ListTasks(10)
		if err != nil {
			return nil, err
		}
		sessions, _ := d.Board.ListSessions(false)
		disc := agents.Discover(d.DefaultCwd, sessions, tasks)
		alive, err := d.Board.ListAgentSessionsFiltered(board.AgentSessionFilter{
			AliveOnly: true,
			Agent:     strArg(args, "agent_id", ""),
			Cwd:       strArg(args, "cwd", ""),
		})
		if err != nil {
			return nil, err
		}
		disc.AgentSessions = alive
		disc.Coordinator, err = d.Board.GetCoordinator()
		if err != nil {
			return nil, err
		}
		disc.CoordinatorStatus = board.CoordinatorStatus(disc.Coordinator, time.Now())
		disc.Pool, err = d.Board.PoolStatus(agents.Families(disc.Agents))
		if err == nil {
			summary := agents.BuildSlotSummary(disc.Agents, disc.Pool)
			disc.FreeSlots = &summary
		}
		return disc, err
	case "a2a_delegate_group":
		return d.callDelegateGroup(ctx, args)
	case "a2a_cleanup_worktree":
		return d.callCleanupWorktree(ctx, args)
	case "a2a_task_checkpoint":
		return d.callCheckpoint(ctx, args)
	case "a2a_restore_checkpoint":
		return d.callRestoreCheckpoint(ctx, args)
	case "a2a_group_status":
		return d.callGroupStatus(args)
	case "a2a_agent_role":
		return d.callAgentRole(ctx, args)
	case "a2a_pool":
		return d.CallPool(args, d.PoolActor)
	case "a2a_coordinator_lease":
		return d.callCoordinatorLease(ctx, args)
	case "a2a_handoff":
		return d.callHandoff(ctx, args)
	case "acp_delegate_to_agy":
		return d.callDelegateAgy(ctx, args)
	case "a2a_delegate_to_codex":
		return d.callDelegateCodex(ctx, args)
	case "a2a_delegate_to_claude":
		return d.callDelegateClaude(ctx, args)
	case "a2a_delegate_to_agent":
		return d.callDelegateAgent(ctx, args)
	case "acp_session_control":
		return d.callSessionControl(args)
	case "a2a_send_message":
		return d.callSendMessage(ctx, args)
	case "a2a_request_work":
		return d.callRequestWork(ctx, args)
	case "a2a_rollcall":
		return d.callRollcall(ctx, args)
	case "a2a_register_session":
		return d.callRegisterSession(ctx, args)
	case "a2a_list_sessions":
		return d.callListSessions(args)
	case "a2a_close_session":
		return d.callCloseSession(args)
	case "a2a_wait_message":
		return d.callWaitMessage(ctx, args)
	case "a2a_receive_messages":
		return d.callReceiveMessages(args)
	case "a2a_task_status":
		return d.callTaskStatus(args)
	case "a2a_task_queue":
		return d.callTaskQueue(ctx, args)
	default:
		return nil, fmt.Errorf("%s: %w", name, ErrUnknownTool)
	}
}

// WatchSnapshot 은 보드 스냅샷과 실제 등록된 카드 기준 계열별 여유 슬롯을 함께 읽는다(#97).
func (d *Dispatcher) WatchSnapshot() (board.Snapshot, SlotSummary, error) {
	cards := agents.Cards()
	snap, pool, err := d.Board.SnapshotWithPool(agents.Families(cards))
	if err != nil {
		return board.Snapshot{}, SlotSummary{}, err
	}
	return snap, agents.BuildSlotSummary(cards, pool), nil
}

// slotSummary 는 실제 등록된 카드 기준의 현재 여유 슬롯 요약을 돌려준다(#97).
func (d *Dispatcher) slotSummary() *SlotSummary {
	cards := agents.Cards()
	pool, err := d.Board.PoolStatus(agents.Families(cards))
	if err != nil {
		return nil
	}
	summary := agents.BuildSlotSummary(cards, pool)
	return &summary
}

// asyncContext 는 async 작업용 컨텍스트다. 요청 컨텍스트와 분리하되 AsyncTimeout 은 지킨다.
func (d *Dispatcher) asyncContext() (context.Context, context.CancelFunc) {
	if d.AsyncTimeout > 0 {
		return context.WithTimeout(context.Background(), d.AsyncTimeout)
	}
	return context.WithCancel(context.Background())
}

// resolveAgentSession 은 이어갈 세션 ID 와 작업 디렉터리를 정한다.
// 명명 세션을 이어가는데 cwd 를 주지 않았으면 그 세션을 만든 디렉터리를 쓴다.
// 에이전트 세션(Claude Code·ACP)은 프로젝트 디렉터리에 묶여 있어 다른 디렉터리에서는 이어지지 않는다.
func (d *Dispatcher) resolveAgentSession(agent string, args map[string]any, idKey string) (string, string) {
	id := strArg(args, idKey, "")
	cwd := strArg(args, "cwd", "")
	if name := strArg(args, "session_name", ""); name != "" && (id == "" || cwd == "") {
		if rec, err := d.Board.ResolveSession(name, agent); err == nil {
			if id == "" {
				id = rec.SessionID
			}
			if cwd == "" {
				cwd = rec.Cwd
			}
		}
	}
	if cwd == "" {
		cwd = d.DefaultCwd
	}
	return id, cwd
}

func (d *Dispatcher) callTaskStatus(args map[string]any) (any, error) {
	taskID := strArg(args, "task_id", "")
	state := strArg(args, "state", "")
	if taskID == "" {
		return d.listFilteredTasks(args, state)
	}
	cur, err := d.Board.GetTask(taskID)
	if err != nil {
		return nil, err
	}
	if state != "" {
		updated, err := d.Board.UpsertTask(cur.Creator, cur.Assignee, cur.Title, state, taskID, "")
		if err == nil && state != "working" {
			d.triggerSchedule()
		}
		if err != nil {
			return nil, err
		}
		if state == "canceled" {
			d.cancelActiveJob(taskID)
		}
		return updated, nil
	}
	return cur, nil
}

func (d *Dispatcher) listFilteredTasks(args map[string]any, stateFilter string) (TaskListResponse, error) {
	mine := boolArg(args, "mine", false)
	creator := strArg(args, "creator", "")
	if mine && creator == "" {
		creator = d.caller(args)
	}
	assignee := strArg(args, "assignee", "")
	limit := 20
	if v, ok := args["limit"]; ok && v != nil {
		n, err := poolInt(v, "limit")
		if err != nil {
			return TaskListResponse{}, err
		}
		if n < 1 || n > 200 {
			return TaskListResponse{}, fmt.Errorf("limit 은 1~200 이어야 합니다: %d", n)
		}
		limit = n
	}
	filtered := mine || creator != "" || assignee != "" || stateFilter != ""
	fetchLimit := limit
	if filtered {
		fetchLimit = 0
	}
	tasks, err := d.Board.ListTasks(fetchLimit)
	if err != nil {
		return TaskListResponse{}, err
	}
	if !filtered {
		return TaskListResponse{Tasks: tasks}, nil
	}
	matched := filterTasks(tasks, creator, assignee, stateFilter)
	summary := summarizeTasks(matched)
	if len(matched) > limit {
		matched = matched[:limit]
	}
	return TaskListResponse{Creator: creator, Summary: summary, Tasks: matched}, nil
}

func strArg(m map[string]any, k, def string) string {
	if v, ok := m[k]; ok {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return def
}

func boolArg(m map[string]any, k string, def bool) bool {
	if v, ok := m[k]; ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return def
}
