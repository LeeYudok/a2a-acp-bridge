package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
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

// callRegisterSession 은 대화형 세션을 등록한다(#89·#91).
// session_id 가 비어 있으면 같은 에이전트·작업 폴더·이름의 열린 세션을 재사용하거나 새로 만든다.
func (d *Dispatcher) callRegisterSession(ctx context.Context, args map[string]any) (any, error) {
	agentID := strArg(args, "agent_id", "")
	if agentID == "" {
		agentID = d.caller(args)
	}
	workspace := strArg(args, "workspace", "")
	if workspace == "" {
		workspace = strArg(args, "cwd", d.DefaultCwd)
	}
	sess, err := d.Board.RegisterAgentSessionInputContext(ctx, board.AgentSessionInput{
		SessionID: strArg(args, "session_id", ""),
		Agent:     agentID,
		Name:      strArg(args, "name", ""),
		Workspace: workspace,
	})
	if err != nil {
		return nil, fmt.Errorf("a2a_register_session: %w", err)
	}
	return AgentSession{Session: sess, Waiting: true}, nil
}

// callListSessions 는 등록된 대화형 세션 목록을 돌려준다(#89·#91)
func (d *Dispatcher) callListSessions(args map[string]any) (any, error) {
	sessions, err := d.Board.ListAgentSessionsFiltered(board.AgentSessionFilter{
		IncludeClosed: boolArg(args, "include_closed", false),
		AliveOnly:     boolArg(args, "alive_only", false),
		Agent:         strArg(args, "agent_id", ""),
		Cwd:           strArg(args, "cwd", ""),
	})
	if err != nil {
		return nil, err
	}
	return SessionListResponse{Sessions: sessions}, nil
}

// callReceiveMessages 는 에이전트 또는 대화형 세션 기준으로 수신함을 조회한다(#89).
// session_id 가 있으면 자기 세션 앞 메시지와 종류 전체 앞 메시지를 함께 돌려주고 heartbeat 를 갱신한다.
func (d *Dispatcher) callReceiveMessages(args map[string]any) (any, error) {
	// order 는 생략했을 때만 newest 로 본다. 빈 문자열·다른 타입은 읽음 처리 전에 거절한다(PR #94 리뷰).
	order := "newest"
	if v, ok := args["order"]; ok {
		s, isStr := v.(string)
		if !isStr || (s != "newest" && s != "oldest") {
			return nil, fmt.Errorf("a2a_receive_messages: order 는 newest 또는 oldest 입니다: %v", v)
		}
		order = s
	}
	sessionID := strArg(args, "session_id", "")
	agentID := strArg(args, "agent_id", "")
	if sessionID != "" {
		sess, err := d.Board.ResolveAgentSession(sessionID)
		if err != nil {
			return nil, fmt.Errorf("a2a_receive_messages: session_id: %w", err)
		}
		if agentID != "" && agentID != sess.Agent {
			return nil, fmt.Errorf("a2a_receive_messages: session_id %s 의 에이전트는 %s 인데 agent_id=%s 입니다", sessionID, sess.Agent, agentID)
		}
		agentID = sess.Agent
		_, _ = d.Board.TouchAgentSession(sessionID)
	} else if agentID == "" {
		agentID = "agy"
	}
	in, err := d.Board.ReceiveInboxForSession(agentID, sessionID, boolArg(args, "unread_only", true), boolArg(args, "mark_read", true), 20, order == "oldest")
	if err != nil {
		return nil, err
	}
	return ReceiveResponse{
		AgentID: agentID, SessionID: sessionID,
		Count: len(in.Messages), Total: in.Total, Truncated: in.Truncated, Messages: in.Messages,
	}, nil
}

// resolveFromSession 은 위임 요청의 from_session(또는 CallerSession)을 검증하고 발신 에이전트를 보완한다(#89).
func (d *Dispatcher) resolveFromSession(args map[string]any, from string) (string, string, error) {
	sid := d.callerSession(args)
	if sid == "" {
		return from, "", nil
	}
	sess, err := d.Board.ResolveAgentSession(sid)
	if err != nil {
		return "", "", fmt.Errorf("from_session %s: %w", sid, err)
	}
	if from != "" && from != agents.User && from != sess.Agent {
		return "", "", fmt.Errorf("from_session %s 의 에이전트는 %s 인데 from_agent=%s 입니다", sid, sess.Agent, from)
	}
	if from == "" || from == agents.User {
		from = sess.Agent
	}
	return from, sess.SessionID, nil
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
