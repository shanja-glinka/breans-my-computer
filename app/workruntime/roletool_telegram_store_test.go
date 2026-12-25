package workruntime

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// RecordToolCallWithPeer keeps a call of memTools with the recipient it names, as the store of a Work keeps it.
func (m *memTools) RecordToolCallWithPeer(_ context.Context, workID, ex, role, name, digest, outcome, peer string, at int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, workstate.ToolCall{WorkID: workID, ExecutionRequestID: ex, RoleKey: role, ToolName: name, Digest: digest, Outcome: outcome, Peer: peer, CalledAtMs: at})
	return nil
}
