package acp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// ErrSessionNotFound 는 풀에 해당 세션의 살아있는 워커가 없을 때 반환한다
var ErrSessionNotFound = errors.New("세션을 찾을 수 없음")

// TurnResult 는 ACP 프롬프트 턴 하나의 결과다
type TurnResult struct {
	SessionID      string
	Response       string
	ToolCalls      []string
	StopReason     string
	ReusedProcess  bool
	ExplicitCancel bool
}

// WorkerStatus 는 상주 ACP 워커 프로세스 상태 스냅샷이다
type WorkerStatus struct {
	SessionID      string `json:"session_id"`
	PID            int    `json:"pid"`
	Cwd            string `json:"cwd"`
	Mode           string `json:"mode,omitempty"`
	Model          string `json:"model,omitempty"`
	ActivePrompt   bool   `json:"active_prompt"`
	SupportsResume bool   `json:"supports_resume"`
	TurnCount      int64  `json:"turn_count"`
}

// SessionPool 은 acpx 스타일의 상주 ACP 세션 프로세스 풀이다
type SessionPool struct {
	mu      sync.Mutex
	command []string
	workers map[string]*worker
	// idleTTL 과 stopReaper 는 유휴 워커 정리 루프 상태다(#92). idle.go 가 다룬다.
	idleTTL    time.Duration
	stopReaper chan struct{}
}

// NewSessionPool 은 지정한 ACP 실행 명령으로 SessionPool 을 만든다.
// command 가 비어 있으면 A2A_ACP_COMMAND, 그다음 `agy acp --dangerously-skip-permissions` 를 쓴다.
func NewSessionPool(command []string) *SessionPool {
	return &SessionPool{
		command: command,
		workers: make(map[string]*worker),
	}
}

func (p *SessionPool) resolveCommand() []string {
	if len(p.command) > 0 {
		return p.command
	}
	if env := os.Getenv("A2A_ACP_COMMAND"); env != "" {
		if fields := strings.Fields(env); len(fields) > 0 {
			return fields
		}
	}
	return []string{"agy", "acp", "--dangerously-skip-permissions"}
}

// Prompt 는 상주 워커를 재사용하거나 새로 띄워 ACP 프롬프트 턴을 실행한다
func (p *SessionPool) Prompt(ctx context.Context, cwd, promptText, sessionID string) (TurnResult, error) {
	return p.PromptWithOptions(ctx, cwd, promptText, sessionID, "", "")
}

// PromptWithOptions 는 필요 시 모드·모델을 선적용한 뒤 상주 워커에서 프롬프트 턴을 실행한다.
// 재사용한 워커가 실패하면 한 번 새 워커로 다시 시도한다.
func (p *SessionPool) PromptWithOptions(ctx context.Context, cwd, promptText, sessionID, mode, model string) (TurnResult, error) {
	return p.PromptNotify(ctx, cwd, promptText, sessionID, mode, model, nil)
}

// PromptNotify 는 PromptWithOptions 와 같되, 턴을 예약한 직후 프롬프트 전송 전에 세션 ID 를 onSession 에 알린다.
// 재사용 워커가 실패해 새 워커로 다시 시도하면 새 세션 ID 로 한 번 더 알린다.
func (p *SessionPool) PromptNotify(ctx context.Context, cwd, promptText, sessionID, mode, model string, onSession func(string)) (TurnResult, error) {
	if ctx.Err() != nil {
		return TurnResult{SessionID: sessionID, StopReason: "cancelled"}, nil
	}
	w, reused, err := p.acquireWorker(ctx, cwd, sessionID)
	if err != nil {
		return TurnResult{}, err
	}
	res, err := w.runPromptTurn(ctx, promptText, reused, mode, model, onSession)
	p.releaseWorker(w)
	if err == nil && w.isAlive() {
		return res, nil
	}
	p.evictWorker(w.sessionID, w)
	if !reused || ctx.Err() != nil || err == nil {
		return res, err
	}
	w2, _, err2 := p.acquireWorker(ctx, cwd, w.sessionID)
	if err2 != nil {
		return TurnResult{}, err
	}
	defer p.releaseWorker(w2)
	if w2.sessionID != w.sessionID {
		// 재시도가 맥락 없는 새 세션으로 바뀌면 조용히 이어가지 않는다
		p.evictWorker(w2.sessionID, w2)
		return TurnResult{}, err
	}
	return w2.runPromptTurn(ctx, promptText, false, mode, model, onSession)
}

func (p *SessionPool) acquireWorker(ctx context.Context, cwd, sessionID string) (*worker, bool, error) {
	p.mu.Lock()
	if sessionID != "" {
		if existing, ok := p.workers[sessionID]; ok && existing.isAlive() {
			existing.users++
			p.mu.Unlock()
			return existing, true, nil
		}
	}
	p.mu.Unlock()

	created, err := spawnWorker(ctx, p.resolveCommand(), cwd, sessionID)
	if err != nil {
		return nil, false, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if existing, ok := p.workers[created.sessionID]; ok && existing.isAlive() {
		created.killProcess()
		existing.users++
		return existing, true, nil
	}
	created.users++
	p.workers[created.sessionID] = created
	return created, false, nil
}

func (p *SessionPool) evictWorker(sessionID string, target *worker) {
	p.mu.Lock()
	if cur, ok := p.workers[sessionID]; ok && (target == nil || cur == target) {
		delete(p.workers, sessionID)
		p.mu.Unlock()
		cur.killProcess()
		return
	}
	p.mu.Unlock()
}

// ErrReconnectFailed 는 요청한 세션에 다시 붙지 못하고 다른 세션이 열렸을 때 반환한다
var ErrReconnectFailed = errors.New("ACP 세션 재연결 실패")

// Reconnect 는 세션 sessionID 에 붙은 상주 워커를 확보한다. 런타임이 그 세션을 되살리지 못하면
// 새로 열린 세션을 닫고 ErrReconnectFailed 를 반환한다. 재시작 후 작업 재개에 쓴다(#60).
func (p *SessionPool) Reconnect(cwd, sessionID string) error {
	return p.ReconnectContext(context.Background(), cwd, sessionID)
}

// ReconnectContext bounds the startup and session load with ctx.
func (p *SessionPool) ReconnectContext(ctx context.Context, cwd, sessionID string) error {
	w, _, err := p.acquireWorker(ctx, cwd, sessionID)
	if err != nil {
		return err
	}
	defer p.releaseWorker(w)
	if w.sessionID != sessionID {
		p.evictWorker(w.sessionID, w)
		return fmt.Errorf("%s: %w", sessionID, ErrReconnectFailed)
	}
	return nil
}

// Cancel 은 실행 중인 ACP 세션에 비선점 session/cancel 알림을 보낸다
func (p *SessionPool) Cancel(sessionID string) error {
	p.mu.Lock()
	w, ok := p.workers[sessionID]
	p.mu.Unlock()
	if !ok || !w.isAlive() {
		return fmt.Errorf("%s: %w", sessionID, ErrSessionNotFound)
	}
	w.cancelTurn()
	return nil
}

// SetMode 는 상주 또는 재연결한 ACP 세션의 실행 모드(auto|accept-edits|plan)를 바꾼다
func (p *SessionPool) SetMode(cwd, sessionID, modeID string) error {
	w, _, err := p.acquireWorker(context.Background(), cwd, sessionID)
	if err != nil {
		return err
	}
	defer p.releaseWorker(w)
	w.turnMu.Lock()
	defer w.turnMu.Unlock()
	return w.applyModeLocked(modeID)
}

// SetModel 은 ACP 세션의 모델(session/set_config_option 또는 session/set_model)을 바꾼다
func (p *SessionPool) SetModel(cwd, sessionID, modelID string) error {
	w, _, err := p.acquireWorker(context.Background(), cwd, sessionID)
	if err != nil {
		return err
	}
	defer p.releaseWorker(w)
	w.turnMu.Lock()
	defer w.turnMu.Unlock()
	return w.applyModelLocked(modelID)
}

// CloseSession 은 ACP session/close 를 호출하고 상주 워커 프로세스를 종료한다
func (p *SessionPool) CloseSession(sessionID string) error {
	p.mu.Lock()
	w, ok := p.workers[sessionID]
	if ok {
		delete(p.workers, sessionID)
	}
	p.mu.Unlock()
	if !ok {
		return nil
	}
	w.gracefulClose()
	return nil
}

// DiscardSession stops a worker without waiting for a session/close response.
func (p *SessionPool) DiscardSession(sessionID string) { p.evictWorker(sessionID, nil) }

// CloseAll 은 유휴 정리 루프를 멈추고 풀의 모든 상주 ACP 워커 프로세스를 정리한다
func (p *SessionPool) CloseAll() {
	p.mu.Lock()
	p.setIdleTTLLocked(0)
	all := make([]*worker, 0, len(p.workers))
	for id, w := range p.workers {
		delete(p.workers, id)
		all = append(all, w)
	}
	p.mu.Unlock()
	for _, w := range all {
		w.killProcess()
	}
}

// Snapshots 는 현재 살아있는 모든 ACP 워커의 상태 목록을 반환한다
func (p *SessionPool) Snapshots() []WorkerStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := []WorkerStatus{}
	for _, w := range p.workers {
		if !w.isAlive() {
			continue
		}
		pid := 0
		if w.cmd != nil && w.cmd.Process != nil {
			pid = w.cmd.Process.Pid
		}
		out = append(out, WorkerStatus{
			SessionID:      w.sessionID,
			PID:            pid,
			Cwd:            w.cwd,
			Mode:           w.getMode(),
			Model:          w.getModel(),
			ActivePrompt:   w.activePrompt.Load(),
			SupportsResume: w.supportsResume,
			TurnCount:      w.turnCount.Load(),
		})
	}
	return out
}
