package acp

import (
	"context"
	"testing"

	"github.com/LeeYudok/dok3-orchestrator/internal/acp/acptest"
)

// 세션 ID 가 알려진 직후, 프롬프트 전송 전에 들어온 취소는 무시되면 안 된다.
func TestCancelBeforePromptSendStopsTurn(t *testing.T) {
	pool := NewSessionPool(acptest.Command(t))
	t.Cleanup(pool.CloseAll)
	res, err := pool.PromptNotify(context.Background(), t.TempDir(), "일반 프롬프트", "", "", "", func(sid string) {
		if err := pool.Cancel(sid); err != nil {
			t.Errorf("Cancel 실패: %v", err)
		}
	})
	if err != nil {
		t.Fatalf("PromptNotify 실패: %v", err)
	}
	if res.StopReason != "cancelled" || res.Response != "" {
		t.Fatalf("결과 = %q/%q, 원하는 값 cancelled/빈 응답", res.StopReason, res.Response)
	}
}

// 끝난 턴의 ctx 취소나 유휴 워커 취소는 같은 세션의 다음 턴을 취소하지 않는다.
func TestStaleCancelDoesNotAffectNextTurn(t *testing.T) {
	pool := NewSessionPool(acptest.Command(t))
	t.Cleanup(pool.CloseAll)
	cwd := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	first, err := pool.PromptWithOptions(ctx, cwd, "첫 턴", "", "", "")
	if err != nil {
		t.Fatalf("첫 턴 실패: %v", err)
	}
	cancel()
	if err := pool.Cancel(first.SessionID); err != nil {
		t.Fatalf("유휴 Cancel 실패: %v", err)
	}
	next, err := pool.PromptWithOptions(context.Background(), cwd, "다음 턴", first.SessionID, "", "")
	if err != nil {
		t.Fatalf("다음 턴 실패: %v", err)
	}
	if next.StopReason != "end_turn" || next.Response == "" {
		t.Fatalf("다음 턴 = %q/%q, 원하는 값 end_turn/응답 있음", next.StopReason, next.Response)
	}
}

// 이미 취소된 ctx 로 시작한 턴은 프롬프트를 보내지 않는다.
func TestTurnWithCancelledContextIsNotSent(t *testing.T) {
	pool := NewSessionPool(acptest.Command(t))
	t.Cleanup(pool.CloseAll)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := pool.PromptWithOptions(ctx, t.TempDir(), "취소된 턴", "", "", "")
	if err != nil {
		t.Fatalf("PromptWithOptions 실패: %v", err)
	}
	if res.StopReason != "cancelled" || res.Response != "" {
		t.Fatalf("결과 = %q/%q, 원하는 값 cancelled/빈 응답", res.StopReason, res.Response)
	}
}
