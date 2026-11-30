// Package turnwatch bounds a model turn by time since its last progress event.
package turnwatch

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

var ErrStalled = errors.New("agent turn stalled")

type contextKey struct{}

type watch struct {
	mu      sync.Mutex
	last    time.Time
	session func(string)
}

// Start starts the timer. Report can reset it until stop is called.
func Start(parent context.Context, idle time.Duration, session func(string)) (context.Context, func()) {
	w := &watch{last: time.Now(), session: session}
	ctx, cancel := context.WithCancelCause(context.WithValue(parent, contextKey{}, w))
	var timer *time.Timer
	w.mu.Lock()
	timer = time.AfterFunc(idle, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		if left := idle - time.Since(w.last); left > 0 {
			timer.Reset(left)
			return
		}
		cancel(fmt.Errorf("%w: no progress for %s", ErrStalled, idle))
	})
	w.mu.Unlock()
	return ctx, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		cancel(context.Canceled)
		timer.Stop()
	}
}

// Enabled reports whether the caller monitors progress and partial session IDs.
func Enabled(ctx context.Context) bool { return ctx.Value(contextKey{}) != nil }

// Report records a progress event, optionally with the session ID.
func Report(ctx context.Context, sessionID string) {
	w, _ := ctx.Value(contextKey{}).(*watch)
	if w == nil {
		return
	}
	w.mu.Lock()
	if ctx.Err() == nil {
		w.last = time.Now()
	}
	w.mu.Unlock()
	// A complete session event may have been buffered just before timeout.
	if sessionID != "" && w.session != nil {
		w.session(sessionID)
	}
}
