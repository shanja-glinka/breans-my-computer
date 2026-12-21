package orchestration

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/instrumental"
)

// InstrumentalTaskExecutor consumes only explicit instrumental-task envelopes
// through the existing host lease/journal/receipt lifecycle. RuntimeSupported
// proves isolation readiness without model calls before advertising capability.
type InstrumentalTaskExecutor interface {
	RuntimeSupported(context.Context, string) bool
	ExecuteInstrumental(context.Context, Envelope) (TurnResult, error)
}

// TaskWaitJournal seals an acknowledged stopped child wait without a generic
// result receipt; startup recovery must not rewrite that durable wait as unknown.
type TaskWaitJournal interface {
	SealTaskWait(context.Context, string, int64, instrumental.StopProof) error
}
