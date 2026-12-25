package hostworker

import (
	"context"
	"log/slog"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// interruptedWriters lists the attempts whose write intent the journal holds without a terminal: their writer belonged to a
// process that is gone, so nothing proves what it sent.
func (b *LocalWorkLedger) interruptedWriters() []workleasev1.StatusRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []workleasev1.StatusRequest
	for _, r := range b.state.Records {
		if r.State.Intent != nil && r.State.Terminal == nil {
			out = append(out, workleasev1.StatusRequest{Header: wire.V1(), Attempt: r.State.Attempt, LocalVersion: r.State.LocalVersion})
		}
	}
	return out
}

// Recover closes, after a restart, every attempt whose writer the previous process held: each ends OutcomeUnknown with an
// unknown usage, which keeps its debit and leaves the attempt to the reconciliation of the work core (§4.3, «starting» and
// «running» after a restart). A persisted intent is never started again. Call it once, before Run.
func (r *LocalWorkRuntime) Recover(ctx context.Context) {
	for _, req := range r.ledger.interruptedWriters() {
		term := workleasev1.LocalTerminalV1{
			Header: wire.V1(), ExecutionRequestID: req.ExecutionRequestID, NativeTurnID: r.ledger.nativeTurnOf(req.ExecutionRequestID),
			ReportRevision: 1, EndState: workleasev1.OutcomeUnknown, ObservedUsage: &workleasev1.Usage{},
		}
		if err := r.ledger.RecordTerminal(ctx, req, term); err != nil {
			r.log.WarnContext(ctx, "local work attempt not closed after restart", slog.String("execution", req.ExecutionRequestID), slog.Any("error", err))
		}
	}
}
