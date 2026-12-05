package identity

import "context"

type (
	principalKey struct{}
	registryKey  struct{}
)

// WithPrincipal attaches a trusted transport's authenticated identity to ctx.
func WithPrincipal(ctx context.Context, principal Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, principal)
}

// FromContext reports the identity explicitly set by a trusted transport.
func FromContext(ctx context.Context) (Principal, bool) {
	principal, ok := ctx.Value(principalKey{}).(Principal)
	return principal, ok
}

// WithRegistry attaches the credential registry snapshot used to authenticate ctx.
func WithRegistry(ctx context.Context, registry *Registry) context.Context {
	return context.WithValue(ctx, registryKey{}, registry)
}

// RegistryFromContext returns the credential registry snapshot attached to ctx, if any.
func RegistryFromContext(ctx context.Context) (*Registry, bool) {
	registry, ok := ctx.Value(registryKey{}).(*Registry)
	return registry, ok && registry != nil
}
