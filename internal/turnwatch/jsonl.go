package turnwatch

import (
	"bytes"
	"context"
	"time"
)

// PipeWait bounds the time inherited subprocess pipes can delay a canceled CLI.
const PipeWait = 2 * time.Second

// JSONLBuffer retains the original stdout and inspects complete lines as they arrive.
type JSONLBuffer struct {
	Buffer  bytes.Buffer
	scanned int
	next    int
	line    func([]byte)
}

func ObserveJSONL(ctx context.Context, line func([]byte)) *JSONLBuffer {
	if !Enabled(ctx) {
		line = nil
	}
	return &JSONLBuffer{line: line}
}

func (b *JSONLBuffer) Write(p []byte) (int, error) {
	n, err := b.Buffer.Write(p)
	if b.line == nil {
		return n, err
	}
	raw := b.Buffer.Bytes()
	for b.next < len(raw) {
		offset := bytes.IndexByte(raw[b.next:], '\n')
		if offset < 0 {
			b.next = len(raw)
			break
		}
		end := b.next + offset
		b.line(bytes.TrimSpace(raw[b.scanned:end]))
		b.scanned, b.next = end+1, end+1
	}
	return n, err
}
