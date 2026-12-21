// Package requestauth carries verified service-request metadata between
// transport components. Cryptographic verification and domain validation
// remain the responsibility of the middleware that installs the value.
package requestauth

import "context"

const (
	// Header carries a service-only assertion, never browser authority.
	Header = "X-Bff-Assertion"
	// ActorKeyHeader carries a non-authorizing router deduplication key.
	ActorKeyHeader = "X-Bff-Actor-Key"
	// CoreAudience identifies the private Core owner.
	CoreAudience = "breans.core"
	// IdentityAudience identifies the private Identity owner.
	IdentityAudience = "breans.identity"
	// MessengerAudience identifies the private Messenger owner (IMPL-044).
	MessengerAudience = "breans.messenger"
)

type verifiedKey[T any] struct{}

// Verified holds an already validated principal and its verified route scope.
// SessionID is only present for Identity GraphQL; SessionBinding is opaque.
type Verified[T any] struct {
	Actor          T
	Audience       string
	RouteClass     string
	SessionID      string
	SessionBinding string
}

// WithVerified installs middleware-verified metadata. Callers must never
// construct this value directly from unverified request headers.
func WithVerified[T any](ctx context.Context, value Verified[T]) context.Context {
	return context.WithValue(ctx, verifiedKey[T]{}, value)
}

// FromContext returns metadata installed by verifying middleware, not headers.
func FromContext[T any](ctx context.Context) (Verified[T], bool) {
	value, ok := ctx.Value(verifiedKey[T]{}).(Verified[T])
	return value, ok
}
