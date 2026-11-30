package acp

import "context"

// killOnCancel enforces a context even if the ACP process stops reading or writing.
// The returned function waits for an in-flight kill before the worker may be reused.
func (w *worker) killOnCancel(ctx context.Context) func() {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		w.killProcess()
		close(done)
	})
	return func() {
		if !stop() {
			<-done
		}
	}
}
