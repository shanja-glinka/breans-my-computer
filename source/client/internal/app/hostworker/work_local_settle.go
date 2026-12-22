package hostworker

import (
	"context"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// CloseProducer binds a physical close to the exact registered lease and slot.
func (b *LocalWorkLedger) CloseProducer(ctx context.Context, req workleasev1.ProducerClose, closeActual LocalWriterClosure) (workleasev1.ProducerCloseAck, error) {
	if wire.CheckVersion(req.V) != nil || req.Validate() != nil || req.CloseMode != workleasev1.ProcessClosed {
		return workleasev1.ProducerCloseAck{}, workleasev1.ErrInvalid
	}
	if err := b.fenceLocalSlot(ctx, req); err != nil {
		return workleasev1.ProducerCloseAck{}, err
	}
	ack, err := b.CloseWriter(ctx, req.Close, closeActual)
	if err != nil {
		return workleasev1.ProducerCloseAck{}, err
	}
	digest, err := workleasev1.DigestOf(req)
	if err != nil {
		return workleasev1.ProducerCloseAck{}, err
	}
	return workleasev1.ProducerCloseAck{
		ClosedAck: ack, ProducerSlotID: req.ProducerSlotID, LeaseID: req.LeaseID, ProducerDigest: digest,
	}, nil
}

// routeProducer names the producer slot that the fence of a route ends. The fence carries no lease, and one broker holds one slot of a
// route, so anything but exactly one match is not guessed.
func (b *LocalWorkLedger) routeProducer(fence workleasev1.Close) (workleasev1.ProducerClose, bool) {
	if fence.Policy != workleasev1.RoutePolicy || fence.CloseMode != workleasev1.ProcessClosed {
		return workleasev1.ProducerClose{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	found := workleasev1.ProducerClose{Close: fence}
	for id, slot := range b.state.Slots {
		if slot.Scope != fence.Scope || slot.Host != fence.Host || (slot.CloseOperation != "" && slot.CloseOperation != fence.OperationID) {
			continue
		}
		if found.LeaseID != "" {
			return workleasev1.ProducerClose{}, false
		}
		found.ProducerSlotID, found.LeaseID = id, slot.LeaseID
	}
	return found, found.LeaseID != ""
}

func (b *LocalWorkLedger) fenceLocalSlot(ctx context.Context, req workleasev1.ProducerClose) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, slot := range b.state.Slots {
		if id != req.ProducerSlotID && (slot.CloseOperation == req.OperationID || slot.LeaseID == req.LeaseID) {
			return errLocalConflict
		}
	}
	old, exists := b.state.Slots[req.ProducerSlotID]
	if !exists {
		// A possibly delivered sync can be lost before this live broker
		// installs it. Tombstone the slot so the same response cannot arrive later.
		if req.Host != b.host {
			return errLocalStale
		}
		old = localWorkSlot{LeaseID: req.LeaseID, Scope: req.Scope, Host: req.Host}
	}
	if old.LeaseID != req.LeaseID || old.Scope != req.Scope || old.Host != req.Host ||
		(old.CloseOperation != "" && old.CloseOperation != req.OperationID) {
		return errLocalConflict
	}
	old.CloseOperation = req.OperationID
	next := b.copyLocalState()
	next.Slots[req.ProducerSlotID] = old
	if err := b.commitLocalState(ctx, next); err != nil {
		return err
	}
	delete(b.leases, req.LeaseID)
	return nil
}

// LeaseClose assembles a complete debit ledger only after the slot, producer,
// and physical writer fence agree. Individual report ACKs do not erase it.
func (b *LocalWorkLedger) LeaseClose(ack workleasev1.ProducerCloseAck) (workleasev1.LeaseClose, error) {
	if wire.CheckVersion(ack.V) != nil || ack.Validate() != nil || ack.CloseMode != workleasev1.ProcessClosed {
		return workleasev1.LeaseClose{}, workleasev1.ErrInvalid
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	slot, ok := b.state.Slots[ack.ProducerSlotID]
	closure := b.state.Fences[ack.OperationID]
	if !ok || slot.LeaseID != ack.LeaseID || slot.CloseOperation != ack.OperationID || slot.Host != ack.Host ||
		slot.Scope != ack.Scope || closure.Ack == nil || !closure.Ack.Matches(ack.Close) {
		return workleasev1.LeaseClose{}, errLocalStale
	}
	savedDigest, err := workleasev1.DigestOf(closure.Ack)
	if err != nil {
		return workleasev1.LeaseClose{}, err
	}
	receivedDigest, err := workleasev1.DigestOf(ack.ClosedAck)
	if err != nil || receivedDigest != savedDigest {
		return workleasev1.LeaseClose{}, errLocalConflict
	}
	ledger := workleasev1.LeaseClose{LeaseID: ack.LeaseID, Scope: ack.Scope, Producer: ack, Entries: []workleasev1.AttemptReport{}}
	for _, r := range b.state.Records {
		if r.State.LeaseID != ack.LeaseID || r.Debit == 0 {
			continue
		}
		if r.State.Terminal == nil || r.Host != ack.Host || r.State.Scope != ack.Scope {
			return workleasev1.LeaseClose{}, errLocalUncertain
		}
		report := workleasev1.AttemptReport{LeaseID: ack.LeaseID, Debit: r.Debit, Terminal: *r.State.Terminal}
		digest, err := workleasev1.DigestOf(report.Terminal)
		if err != nil {
			return workleasev1.LeaseClose{}, err
		}
		report.Digest = digest
		ledger.Entries = append(ledger.Entries, report)
	}
	slices.SortFunc(ledger.Entries, func(a, b workleasev1.AttemptReport) int { return int(a.Debit - b.Debit) })
	for i, entry := range ledger.Entries {
		if entry.Debit != int64(i)+1 || entry.Debit > workleasev1.MaxTurns {
			return workleasev1.LeaseClose{}, errLocalUncertain
		}
	}
	ledger.MaxDebits = int64(len(ledger.Entries))
	digest, err := ledger.LedgerDigest()
	if err != nil {
		return workleasev1.LeaseClose{}, err
	}
	ledger.Digest = digest
	return ledger, nil
}
