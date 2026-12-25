package orchestration

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/toolv1"
)

// LoopLink is the host's client of the assistant-loop host routes of Orchestrator (IMPL-083): it forwards the agent's tool
// calls. Act is idempotent by the request's action key.
type LoopLink interface {
	Act(ctx context.Context, in loopv1.ActRequest) (loopv1.ActReceipt, error)
}

// LoopBarrierLink is a LoopLink that also asks Orchestrator for the write barrier of an input and for its text reads (IMPL-083 phase 1c
// §2 and §3). It is a separate interface, so an implementation of LoopLink keeps compiling until it adopts the barrier.
type LoopBarrierLink interface {
	LoopLink
	// Write asks Orchestrator for permission to write one operation of an input, and repeats the call with the outcome of that write
	// (IMPL-083 phase 1c §2).
	Write(ctx context.Context, in loopv1.WriteRequest) (loopv1.WriteResponse, error)
	// Read asks Orchestrator for one text read tool call of the agent (IMPL-083 phase 1c §3).
	Read(ctx context.Context, in loopv1.ReadRequest) (toolv1.Response, error)
}
