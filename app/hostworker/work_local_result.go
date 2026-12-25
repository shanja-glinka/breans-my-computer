package hostworker

import (
	"context"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// nativeTurnOf returns the provider turn identity the protected writer recorded for an attempt, or "".
func (b *LocalWorkLedger) nativeTurnOf(executionID string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state.Records[executionID].NativeTurn
}

// MarkRunning stores the native identity captured by the protected writer.
func (b *LocalWorkLedger) MarkRunning(ctx context.Context, req workleasev1.StatusRequest, nativeID string) error {
	if !workleasev1.ValidIDs(nativeID) {
		return workleasev1.ErrInvalid
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	r, err := b.exactRecord(req)
	if err != nil {
		return err
	}
	if r.State.Stage == workleasev1.Running && r.NativeTurn == nativeID {
		return nil
	}
	if r.State.Stage != workleasev1.Starting || r.Host != b.host {
		return errLocalStale
	}
	r.NativeTurn, r.State.Stage = nativeID, workleasev1.Running
	r.State.Version++
	return b.saveLocalRecord(ctx, r)
}

// RecordTerminal journals the typed terminal and pending usage report in one
// commit. A newer report can refine an unknown outcome without starting again.
func (b *LocalWorkLedger) RecordTerminal(ctx context.Context, req workleasev1.StatusRequest, terminal workleasev1.LocalTerminalV1) error {
	if wire.CheckVersion(terminal.V) != nil || terminal.Validate() != nil || terminal.ExecutionRequestID != req.ExecutionRequestID {
		return workleasev1.ErrInvalid
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	r, err := b.exactRecord(req)
	if err != nil {
		return err
	}
	if r.State.Intent == nil || (r.NativeTurn != "" && terminal.NativeTurnID != r.NativeTurn) ||
		(terminal.NoSendProof != nil && (terminal.NoSendProof.BrokerInstance != r.Host.BrokerInstance ||
			terminal.NoSendProof.WriterGeneration != r.State.Intent.WriterGeneration)) {
		return errLocalStale
	}
	if old := r.State.Terminal; old != nil {
		oldDigest, err := workleasev1.DigestOf(old)
		if err != nil {
			return err
		}
		digest, err := workleasev1.DigestOf(terminal)
		if err != nil {
			return err
		}
		if oldDigest == digest {
			return nil
		}
		if !refinesLocalTerminal(*old, terminal) {
			return errLocalConflict
		}
	}
	r.State.Terminal, r.State.Stage = &terminal, workleasev1.Terminal
	r.State.Version++
	report := workleasev1.AttemptReport{LeaseID: r.State.LeaseID, Debit: r.Debit, Terminal: terminal}
	report.Digest, err = workleasev1.DigestOf(report.Terminal)
	if err != nil {
		return err
	}
	next := b.copyLocalState()
	next.Records[req.ExecutionRequestID], next.Reports[req.ExecutionRequestID] = r, report
	return b.commitLocalState(ctx, next)
}

func refinesLocalTerminal(old, next workleasev1.LocalTerminalV1) bool {
	if old.ReportRevision >= next.ReportRevision || (old.NativeTurnID != "" && old.NativeTurnID != next.NativeTurnID) {
		return false
	}
	if old.EndState == workleasev1.OutcomeUnknown {
		return !old.ObservedUsage.Known || next.ObservedUsage.Known
	}
	if old.EndState != next.EndState || old.FinalDigest != next.FinalDigest || old.ObservedUsage.Known || !next.ObservedUsage.Known {
		return false
	}
	if old.FinalActionKey == nil || next.FinalActionKey == nil {
		return old.FinalActionKey == next.FinalActionKey
	}
	return *old.FinalActionKey == *next.FinalActionKey
}

// PendingReports returns a bounded snapshot of reports for one historical host scope.
func (b *LocalWorkLedger) PendingReports(host workleasev1.HostScope) []workleasev1.AttemptReport {
	b.mu.Lock()
	defer b.mu.Unlock()
	ids := make([]string, 0, len(b.state.Reports))
	for id := range b.state.Reports {
		if b.state.Records[id].Host == host {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	out := make([]workleasev1.AttemptReport, 0, min(len(ids), workleasev1.MaxBatch))
	for _, id := range ids[:min(len(ids), workleasev1.MaxBatch)] {
		out = append(out, b.state.Reports[id])
	}
	return out
}

// AckReports removes only exact report revisions accepted by Core.
func (b *LocalWorkLedger) AckReports(ctx context.Context, req workleasev1.SettleRequest, res workleasev1.SettleResponse) error {
	if !res.Matches(req) {
		return workleasev1.ErrInvalid
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	next := b.copyLocalState()
	for _, ack := range res.Reports {
		id := ack.ExecutionRequestID
		if report, ok := next.Reports[id]; ok && next.Records[id].Host == req.Host && ack.Matches(report) {
			delete(next.Reports, id)
		}
	}
	return b.commitLocalState(ctx, next)
}
