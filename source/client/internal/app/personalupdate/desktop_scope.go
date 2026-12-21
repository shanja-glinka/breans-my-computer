package personalupdate

import (
	"context"
)

// DesktopRoleScope is the trusted host policy for a protected Chat or helper turn.
// A helper uses its outer action key for the sender journal.
type DesktopRoleScope struct {
	OuterActionKey string
	ObserveOnly    bool
}

type desktopRoleScopeKey struct{}

// WithDesktopRoleScope binds protected desktop policy to a host-owned tool invocation.
func WithDesktopRoleScope(ctx context.Context, scope DesktopRoleScope) context.Context {
	return context.WithValue(ctx, desktopRoleScopeKey{}, scope)
}

// DesktopRoleScopeFrom reads the host-owned scope of a tool invocation.
func DesktopRoleScopeFrom(ctx context.Context) (DesktopRoleScope, bool) {
	scope, ok := ctx.Value(desktopRoleScopeKey{}).(DesktopRoleScope)
	return scope, ok
}

// DesktopRoleScopeEnv carries the restricted navigation mode to a signed wrapper. The role executor strips inherited values.
const DesktopRoleScopeEnv = "BREANS_DESKTOP_VERIFIED_NAVIGATION"
