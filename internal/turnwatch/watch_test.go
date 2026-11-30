package turnwatch

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestWatchUsesProgressInsteadOfWallClock(t *testing.T) {
	const idle = 200 * time.Millisecond
	ctx, stop := Start(context.Background(), idle, nil)
	defer stop()
	ticker := time.NewTicker(idle / 5)
	defer ticker.Stop()
	for i := 0; i < 8; i++ {
		select {
		case <-ctx.Done():
			t.Fatalf("stalled while updates arrived: %v", context.Cause(ctx))
		case <-ticker.C:
			Report(ctx, "")
		}
	}
	select {
	case <-ctx.Done():
		if !errors.Is(context.Cause(ctx), ErrStalled) {
			t.Fatal(context.Cause(ctx))
		}
	case <-time.After(time.Second):
		t.Fatal("idle timer did not expire")
	}
}

func TestJSONLBufferReportsOnlyCompleteLines(t *testing.T) {
	ctx, stop := Start(context.Background(), time.Minute, nil)
	defer stop()
	var lines []string
	b := ObserveJSONL(ctx, func(line []byte) { lines = append(lines, string(line)) })
	_, _ = b.Write([]byte("par"))
	_, _ = b.Write([]byte("tial\nsecond\ntrailing"))
	if len(lines) != 2 || lines[0] != "partial" || lines[1] != "second" || b.Buffer.String() != "partial\nsecond\ntrailing" {
		t.Fatalf("lines = %q, buffer = %q", lines, b.Buffer.String())
	}
}
