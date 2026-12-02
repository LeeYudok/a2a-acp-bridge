package board

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
)

func TestMessageRequestKeyDeduplicatesAcrossBoardInstances(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.json")
	ctx := WithMessageRequestKey(context.Background(), "session:request")
	first, err := New(path).SendMessageContext(ctx, "codex", "claude", "status", "chat", "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := New(path).SendMessageContext(ctx, "codex", "claude", "status", "chat", "")
	if err != nil || !reflect.DeepEqual(second, first) {
		t.Fatalf("replayed message = %+v, %v; want %+v", second, err, first)
	}
	inbox, err := New(path).ReceiveInbox("claude", false, false, 20, false)
	if err != nil || inbox.Total != 1 {
		t.Fatalf("inbox = %+v, %v; want one message", inbox, err)
	}
	tasks, err := New(path).ListTasks(0)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks = %+v, %v; want one task", tasks, err)
	}
}

func TestReplyRequestKeyDeduplicatesAcrossBoardInstances(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.json")
	b := New(path)
	q, err := b.SendMessage("claude", "codex", "question", "delegate", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithMessageRequestKey(context.Background(), "session:reply")
	first, err := New(path).SendReplyContext(ctx, "codex", "", "answer", "reply", q.MessageID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := New(path).SendReplyContext(ctx, "codex", "", "answer", "reply", q.MessageID)
	if err != nil || !reflect.DeepEqual(second, first) {
		t.Fatalf("replayed reply = %+v, %v; want %+v", second, err, first)
	}
	inbox, err := New(path).ReceiveInbox("claude", false, false, 20, false)
	if err != nil || inbox.Total != 1 {
		t.Fatalf("inbox = %+v, %v; want one reply", inbox, err)
	}
}
