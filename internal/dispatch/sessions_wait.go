package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

// maxWaitMilliseconds 는 a2a_wait_message timeout_ms 상한(10분)이다(#91)
const maxWaitMilliseconds = int64(board.MaxWaitTimeout / time.Millisecond)

// AgentSession 는 a2a_register_session 응답이다
type AgentSession struct {
	Session board.AgentSession `json:"session"`
	Waiting bool               `json:"waiting"`
}

// WaitMessageResponse 는 a2a_wait_message 응답이다. TimedOut 은 시간 안에 메시지가 없었다는 뜻이다.
type WaitMessageResponse struct {
	SessionID string          `json:"session_id,omitempty"`
	AgentID   string          `json:"agent_id,omitempty"`
	TimedOut  bool            `json:"timed_out"`
	WaitedMS  int64           `json:"waited_ms"`
	Count     int             `json:"count"`
	Total     int             `json:"total"`
	Truncated bool            `json:"truncated"`
	Messages  []board.Message `json:"messages"`
}

// SessionListResponse 는 a2a_list_sessions 응답이다
type SessionListResponse struct {
	Sessions []board.AgentSession `json:"sessions"`
}

// callRegisterSession 은 대화형 세션을 등록한다(#91).
// session_id 가 비어 있으면 같은 에이전트·작업 폴더의 열린 세션을 재사용하거나 새로 만든다.
func (d *Dispatcher) callRegisterSession(ctx context.Context, args map[string]any) (any, error) {
	agentID := strArg(args, "agent_id", "")
	if agentID == "" {
		agentID = d.caller(args)
	}
	workspace := strArg(args, "workspace", d.DefaultCwd)
	sess, err := d.Board.RegisterAgentSessionContext(ctx, strArg(args, "session_id", ""), agentID, workspace)
	if err != nil {
		return nil, fmt.Errorf("a2a_register_session: %w", err)
	}
	return AgentSession{Session: sess, Waiting: true}, nil
}

// callListSessions 는 등록된 대화형 세션 목록을 돌려준다
func (d *Dispatcher) callListSessions(args map[string]any) (any, error) {
	sessions, err := d.Board.ListAgentSessions(boolArg(args, "include_closed", false))
	if err != nil {
		return nil, err
	}
	return SessionListResponse{Sessions: sessions}, nil
}

// callCloseSession 은 대화형 세션을 닫힘 처리한다
func (d *Dispatcher) callCloseSession(args map[string]any) (any, error) {
	sessionID := strArg(args, "session_id", "")
	if sessionID == "" {
		return nil, fmt.Errorf("a2a_close_session: session_id 가 필요합니다")
	}
	sess, err := d.Board.CloseAgentSession(sessionID)
	if err != nil {
		return nil, fmt.Errorf("a2a_close_session: %w", err)
	}
	return sess, nil
}

// callWaitMessage 는 대상 앞으로 메시지가 올 때까지 기다린다(Long-Poll, #91).
// 대화형 AGY 창이 이 도구를 백그라운드 태스크로 한 번 띄워 두면 메시지 도착 시 턴이 끝나며 깨어난다.
func (d *Dispatcher) callWaitMessage(ctx context.Context, args map[string]any) (any, error) {
	sessionID := strArg(args, "session_id", "")
	agentID := strArg(args, "agent_id", "")
	if sessionID != "" && agentID == "" {
		// 세션 ID로 등록된 에이전트를 찾아, 세션 지정 없이 온 메시지도 함께 받게 한다.
		if sess, err := d.Board.ListAgentSessions(false); err == nil {
			for _, s := range sess {
				if s.SessionID == sessionID {
					agentID = s.Agent
					break
				}
			}
		}
	}
	if sessionID == "" && agentID == "" {
		agentID = d.caller(args)
	}
	if agentID == "user" && sessionID == "" {
		return nil, fmt.Errorf("a2a_wait_message: agent_id 또는 session_id 가 필요합니다")
	}
	timeout, err := waitTimeout(args)
	if err != nil {
		return nil, err
	}
	started := time.Now()
	in, err := d.Board.WaitMessages(ctx, sessionID, agentID, boolArg(args, "unread_only", true), boolArg(args, "mark_read", true), 20, timeout)
	if err != nil {
		return nil, fmt.Errorf("a2a_wait_message: %w", err)
	}
	return WaitMessageResponse{
		SessionID: sessionID, AgentID: agentID,
		TimedOut: len(in.Messages) == 0, WaitedMS: time.Since(started).Milliseconds(),
		Count: len(in.Messages), Total: in.Total, Truncated: in.Truncated, Messages: in.Messages,
	}, nil
}

// waitTimeout 은 timeout_ms(>0) 또는 timeout_seconds(>0)를 읽어 상한 안으로 자른다.
// 둘 다 없으면 기본 30초, 0 이면 기다리지 않고 바로 조회한다.
func waitTimeout(args map[string]any) (time.Duration, error) {
	raw, ok := args["timeout_ms"]
	if !ok || raw == nil {
		raw, ok = args["timeout_seconds"]
		if !ok || raw == nil {
			return board.DefaultWaitTimeout, nil
		}
		n, err := waitNumber(raw)
		if err != nil {
			return 0, fmt.Errorf("a2a_wait_message: timeout_seconds: %w", err)
		}
		n *= 1000
		if n < 0 || n > maxWaitMilliseconds {
			return 0, fmt.Errorf("a2a_wait_message: timeout_seconds 는 0~%d 사이여야 합니다: %s", maxWaitMilliseconds/1000, raw)
		}
		return time.Duration(n) * time.Millisecond, nil
	}
	n, err := waitNumber(raw)
	if err != nil {
		return 0, fmt.Errorf("a2a_wait_message: timeout_ms: %w", err)
	}
	if n < 0 || n > maxWaitMilliseconds {
		return 0, fmt.Errorf("a2a_wait_message: timeout_ms 는 0~%d 사이여야 합니다: %s", maxWaitMilliseconds, raw)
	}
	return time.Duration(n) * time.Millisecond, nil
}

// waitNumber 는 JSON 숫자를 정수 밀리초로 읽는다. 소수·NaN·범위 초과는 거절한다.
func waitNumber(raw any) (int64, error) {
	switch n := raw.(type) {
	case int:
		return int64(n), nil
	case int64:
		return n, nil
	case uint64:
		if n > uint64(maxWaitMilliseconds) {
			return 0, fmt.Errorf("범위 초과: %d", n)
		}
		return int64(n), nil
	case json.Number:
		v, err := strconv.ParseInt(strings.TrimSpace(n.String()), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("정수여야 합니다: %q", n.String())
		}
		return v, nil
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n || math.Abs(n) > float64(maxWaitMilliseconds) {
			return 0, fmt.Errorf("범위 내 정수여야 합니다: %v", n)
		}
		return int64(n), nil
	default:
		return 0, fmt.Errorf("숫자 형식이 잘못되었습니다(%T)", raw)
	}
}
