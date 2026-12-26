package hostworker

import (
	"context"
	"time"
)

// restoreComputerInput refuses a retained input for the retired agent terminal route.
func (m *WorkSessions) restoreComputerInput(_ context.Context, in *hostInput, _ *keyState, _ map[string]time.Time, _ []*hostInput) {
	m.undeliver(in, "session_tools_unavailable")
}
