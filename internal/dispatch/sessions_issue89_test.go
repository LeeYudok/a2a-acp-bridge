package dispatch

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
)

func initSessionTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init 실패: %v (%s)", err, out)
	}
	return dir
}

func TestDiscoverAndListSessionsByCwdAndHeartbeat(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	ctx := context.Background()
	repo := initSessionTestRepo(t)
	sub := filepath.Join(repo, "cmd", "app")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	otherRepo := initSessionTestRepo(t)

	raw, err := d.CallTool(ctx, "a2a_register_session", map[string]any{
		"agent_id": "agy", "name": "external-app-agy", "cwd": sub,
	})
	if err != nil {
		t.Fatalf("agy 등록 실패: %v", err)
	}
	agySess := raw.(AgentSession).Session
	if agySess.Name != "external-app-agy" || agySess.LastSeenAt <= 0 {
		t.Fatalf("세션 메타데이터 불일치: %+v", agySess)
	}

	raw, err = d.CallTool(ctx, "a2a_register_session", map[string]any{
		"agent_id": "claude", "name": "other", "cwd": otherRepo,
	})
	if err != nil {
		t.Fatalf("claude 등록 실패: %v", err)
	}
	otherSess := raw.(AgentSession).Session

	// a2a_discover_agents 에 살아 있는 대화형 세션이 포함되고 cwd(git toplevel)로 필터된다.
	discRaw, err := d.CallTool(ctx, "a2a_discover_agents", map[string]any{"cwd": repo})
	if err != nil {
		t.Fatalf("a2a_discover_agents 실패: %v", err)
	}
	disc := discRaw.(agents.Discovery)
	if len(disc.AgentSessions) != 1 || disc.AgentSessions[0].SessionID != agySess.SessionID {
		t.Fatalf("discover cwd 필터 결과 = %+v, 원하는 세션 %s", disc.AgentSessions, agySess.SessionID)
	}

	// 닫힌 세션은 discover 에서 빠진다.
	if _, err := d.CallTool(ctx, "a2a_close_session", map[string]any{"session_id": otherSess.SessionID}); err != nil {
		t.Fatal(err)
	}
	discAllRaw, err := d.CallTool(ctx, "a2a_discover_agents", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	discAll := discAllRaw.(agents.Discovery)
	if len(discAll.AgentSessions) != 1 || discAll.AgentSessions[0].SessionID != agySess.SessionID {
		t.Fatalf("전체 discover 살아 있는 세션 = %+v, 원하는 값 [%s]", discAll.AgentSessions, agySess.SessionID)
	}

	// a2a_list_sessions 도 cwd + alive_only 필터를 지원한다.
	listRaw, err := d.CallTool(ctx, "a2a_list_sessions", map[string]any{"cwd": repo, "alive_only": true})
	if err != nil {
		t.Fatal(err)
	}
	if list := listRaw.(SessionListResponse).Sessions; len(list) != 1 || list[0].SessionID != agySess.SessionID {
		t.Fatalf("a2a_list_sessions cwd 필터 = %+v", list)
	}
}

func TestSendAndReceiveMessagesBySession(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	ctx := context.Background()

	s1 := mustRegisterSession(t, d, "agy", "win-1", "/repo/1")
	s2 := mustRegisterSession(t, d, "agy", "win-2", "/repo/2")

	// to_agent 없이 to_session 만 주면 세션 소유 에이전트로 자동 설정된다.
	msgRaw, err := d.CallTool(ctx, "a2a_send_message", map[string]any{
		"from_agent": "claude", "intent": "sync", "content": "1번 창 전용", "to_session": s1.SessionID,
	})
	if err != nil {
		t.Fatalf("to_session 전송 실패: %v", err)
	}
	msg := msgRaw.(board.Message)
	if msg.ToAgent != "agy" || msg.ToSession != s1.SessionID {
		t.Fatalf("메시지 주소 불일치: %+v", msg)
	}

	// to_agent 와 to_session 에이전트가 다르면 거절한다.
	if _, err := d.CallTool(ctx, "a2a_send_message", map[string]any{
		"from_agent": "claude", "to_agent": "codex", "intent": "sync", "content": "불일치", "to_session": s1.SessionID,
	}); err == nil {
		t.Fatal("to_agent 와 to_session 에이전트 불일치를 받아들임")
	}

	// 종류 전체 앞 메시지 추가
	if _, err := d.CallTool(ctx, "a2a_send_message", map[string]any{
		"from_agent": "claude", "to_agent": "agy", "intent": "sync", "content": "전체 agy 공지",
	}); err != nil {
		t.Fatal(err)
	}

	// s1 은 session_id 만 줘도 agent_id="agy" 를 추론해 자기 메시지 + 종류 전체 메시지를 함께 본다.
	r1Raw, err := d.CallTool(ctx, "a2a_receive_messages", map[string]any{"session_id": s1.SessionID, "mark_read": false})
	if err != nil {
		t.Fatalf("s1 receive 실패: %v", err)
	}
	r1 := r1Raw.(ReceiveResponse)
	if r1.AgentID != "agy" || r1.SessionID != s1.SessionID || r1.Count != 2 {
		t.Fatalf("s1 수신 응답 = %+v, count=2 필요", r1)
	}

	// s2 는 s1 전용 메시지를 제외하고 종류 전체 공지만 받는다.
	r2Raw, err := d.CallTool(ctx, "a2a_receive_messages", map[string]any{"session_id": s2.SessionID, "mark_read": false})
	if err != nil {
		t.Fatalf("s2 receive 실패: %v", err)
	}
	r2 := r2Raw.(ReceiveResponse)
	if r2.Count != 1 || r2.Messages[0].Content != "전체 agy 공지" {
		t.Fatalf("s2 수신 응답 = %+v, 전체 공지 1건만 있어야 합니다", r2)
	}

	// 잘못된 session_id·에이전트 불일치는 거절한다.
	if _, err := d.CallTool(ctx, "a2a_receive_messages", map[string]any{"session_id": "sess-missing"}); err == nil {
		t.Fatal("없는 session_id 를 받아들임")
	}
	if _, err := d.CallTool(ctx, "a2a_receive_messages", map[string]any{"agent_id": "codex", "session_id": s1.SessionID}); err == nil {
		t.Fatal("agent_id 와 session_id 불일치를 받아들임")
	}
}

func TestDelegationRoutesCompletionReplyToFromSession(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	ctx := context.Background()

	s1 := mustRegisterSession(t, d, "claude", "main-win", "/repo/external-app")
	s2 := mustRegisterSession(t, d, "claude", "other-win", "/repo/other")

	// s1 세션으로 위임한다. 완료 reply 는 s1 앞(to_session)으로 남아야 한다.
	raw, err := d.CallTool(ctx, "acp_delegate_to_agy", map[string]any{
		"from_agent":       "claude",
		"from_session":     s1.SessionID,
		"prompt":           "세션 완료 통보 확인",
		"until_done":       false,
		"judge":            "off",
		"require_evidence": false,
		"fallback":         "none",
	})
	if err != nil {
		t.Fatalf("acp_delegate_to_agy 실패: %v", err)
	}
	res := raw.(AgyDelegateResult)
	task, err := d.Board.GetTask(res.TaskID)
	if err != nil {
		t.Fatalf("GetTask 실패: %v", err)
	}
	if task.CreatorSession != s1.SessionID {
		t.Fatalf("Task.CreatorSession = %q, 원하는 값 %q", task.CreatorSession, s1.SessionID)
	}

	r1Raw, err := d.CallTool(ctx, "a2a_receive_messages", map[string]any{"session_id": s1.SessionID, "mark_read": false})
	if err != nil {
		t.Fatal(err)
	}
	r1 := r1Raw.(ReceiveResponse)
	if r1.Count != 1 || r1.Messages[0].Intent != "reply" || r1.Messages[0].ToSession != s1.SessionID {
		t.Fatalf("s1 완료 reply 불일치: %+v", r1)
	}

	r2Raw, err := d.CallTool(ctx, "a2a_receive_messages", map[string]any{"session_id": s2.SessionID, "mark_read": false})
	if err != nil {
		t.Fatal(err)
	}
	if r2 := r2Raw.(ReceiveResponse); r2.Count != 0 {
		t.Fatalf("s2 는 s1 이 맡긴 작업의 완료 reply 를 받으면 안 됩니다: %+v", r2)
	}

	// 존재하지 않는 from_session 이나 에이전트 불일치는 위임 시작 전 거절한다.
	if _, err := d.CallTool(ctx, "acp_delegate_to_agy", map[string]any{
		"from_agent": "codex", "from_session": s1.SessionID, "prompt": "x", "until_done": false, "judge": "off", "fallback": "none",
	}); err == nil {
		t.Fatal("from_session 에이전트 불일치를 받아들임")
	}
}

func mustRegisterSession(t *testing.T, d *Dispatcher, agentID, name, cwd string) board.AgentSession {
	t.Helper()
	raw, err := d.CallTool(context.Background(), "a2a_register_session", map[string]any{
		"agent_id": agentID, "name": name, "cwd": cwd,
	})
	if err != nil {
		t.Fatalf("세션 등록 실패(%s/%s): %v", agentID, name, err)
	}
	return raw.(AgentSession).Session
}
