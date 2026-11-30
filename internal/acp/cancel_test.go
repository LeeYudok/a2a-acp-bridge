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
