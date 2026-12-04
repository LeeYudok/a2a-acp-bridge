package turnwatch

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestWatchUsesProgressInsteadOfWallClock(t *testing.T) {
	// idle 을 짧게 두면 race 빌드에서 여러 패키지가 동시에 돌 때 티커가 밀려 진행 이벤트 사이 간격이
	// idle 을 넘기고 간헐적으로 stalled 가 된다. 진행 간격(idle/10)과 idle 사이에 여유를 두어
	// 느린 스케줄링에서도 "진행이 있으면 멈추지 않는다"는 검사 의도만 남긴다.
	const idle = time.Second
	ctx, stop := Start(context.Background(), idle, nil)
	defer stop()
	ticker := time.NewTicker(idle / 10)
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
	case <-time.After(3 * idle):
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
