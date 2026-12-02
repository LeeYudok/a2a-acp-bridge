package dispatch

import (
	"context"
	"testing"
)

// TestReceiveRejectsInvalidOrderBeforeMarkingRead 는 order 가 빈 문자열·다른 타입이면
// 읽음 처리 없이 거절하는지 본다(PR #94 Codex 리뷰).
func TestReceiveRejectsInvalidOrderBeforeMarkingRead(t *testing.T) {
	d := newTestDispatcher(t, newMockPool(t))
	ctx := context.Background()
	if _, err := d.Board.SendMessage("agy", "claude", "hello", "sync", ""); err != nil {
		t.Fatalf("SendMessage 실패: %v", err)
	}
	for _, bad := range []any{"", 123, "latest"} {
		if _, err := d.CallTool(ctx, "a2a_receive_messages", map[string]any{"agent_id": "claude", "order": bad}); err == nil {
			t.Fatalf("order=%v 를 받아들임", bad)
		}
	}
	unread, err := d.Board.ReceiveMessages("claude", true, false, 0)
	if err != nil || len(unread) != 1 {
		t.Fatalf("잘못된 order 호출 뒤에도 미읽음 1건이 남아야 합니다: len=%d err=%v", len(unread), err)
	}
	raw, err := d.CallTool(ctx, "a2a_receive_messages", map[string]any{"agent_id": "claude", "order": "oldest", "mark_read": false})
	if err != nil {
		t.Fatalf("order=oldest 실패: %v", err)
	}
	if r, ok := raw.(ReceiveResponse); !ok || r.Count != 1 || r.Total != 1 || r.Truncated {
		t.Fatalf("응답 불일치: %+v", raw)
	}
}
