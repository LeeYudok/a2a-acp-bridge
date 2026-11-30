package dispatch

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/turnwatch"
)

func jobIdleTimeout(job board.TaskJob) time.Duration {
	if idle, _ := time.ParseDuration(job.StallTimeout); idle > 0 {
		return idle
	}
	return 10 * time.Minute
}

// runWatchedTurn keeps the turn timeout separate from the whole job context.
func runWatchedTurn(ctx context.Context, backend jobBackend, t *agyTurn, job board.TaskJob, prompt string, session func(string)) (jobTurn, error) {
	wctx, stop := watchTurn(ctx, backend, job, session)
	defer stop()
	// Stream callbacks may record a session while the CLI is running. The backend
	// reads a copy so it always sees the ID with which this turn was started.
	turn := *t
	out, err := backend.turn(wctx, &turn, prompt, session)
	if cause := context.Cause(wctx); !out.ExplicitCancel && errors.Is(cause, turnwatch.ErrStalled) {
		return out, cause
	}
	return out, err
}

func watchTurn(ctx context.Context, backend jobBackend, job board.TaskJob, session func(string)) (context.Context, func()) {
	idle := jobIdleTimeout(job)
	switch backend.(type) {
	case acpBackend, codexBackend, piBackend:
		return turnwatch.Start(ctx, idle, session)
	case claudeBackend:
		return context.WithTimeoutCause(ctx, idle, fmt.Errorf("%w: turn exceeded %s", turnwatch.ErrStalled, idle))
	default:
		return ctx, func() {}
	}
}

func reconnectJob(ctx context.Context, r *jobRun, job board.TaskJob) error {
	wctx, cancel := context.WithTimeout(ctx, jobIdleTimeout(job))
	defer cancel()
	return r.backend.reconnect(wctx, r.t.cwd, r.t.sid)
}
