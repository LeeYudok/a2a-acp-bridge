package dispatch

import "context"

type privilegedActorKey struct{}

// WithPrivilegedActor binds a transport-established actor, including anonymous callers.
func WithPrivilegedActor(ctx context.Context, actor string) context.Context {
	return context.WithValue(ctx, privilegedActorKey{}, actor)
}

// PrivilegedActor returns the transport identity or the host-configured MCP identity.
func (d *Dispatcher) PrivilegedActor(ctx context.Context) string {
	if actor, ok := ctx.Value(privilegedActorKey{}).(string); ok {
		return actor
	}
	return d.PoolActor
}
