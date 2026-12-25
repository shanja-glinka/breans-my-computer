package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// A route closed only because its model was retired lets the running turn finish (D-218 item 2): the first pass commits the fence and
// stops nothing, and the pass after the turn reports the writer closed. Any other route close stops the turn.
func TestLocalWorkRouteOfARetiredModelLetsTheRunningTurnFinish(t *testing.T) {
	b, _, start, _ := newLocalWorkFixture(t)
	ctx := t.Context()
	if _, err := b.Accept(ctx, start); err != nil {
		t.Fatal(err)
	}
	attempt := workleasev1.StatusRequest{Header: wire.V1(), Attempt: start.Attempt}
	if _, err := b.BeginWrite(ctx, attempt, 1, time.Time{}); err != nil {
		t.Fatal(err)
	}
	stops := 0
	r := &LocalWorkRuntime{running: map[string]context.CancelFunc{start.ExecutionRequestID: func() { stops++ }}}
	fence := workleasev1.Close{
		Header: wire.V1(), OperationID: "route-succession", Scope: start.Scope, Host: b.host, Policy: workleasev1.RoutePolicy,
		PolicySubjectID: workleasev1.SuccessionSubject, OldGeneration: start.Scope.RouteEpoch, NewGeneration: start.Scope.RouteEpoch + 1,
		CloseMode: workleasev1.ProcessClosed,
	}
	if _, err := b.CloseWriter(ctx, fence, r.closeWriters); !errors.Is(err, errLocalDraining) || stops != 0 {
		t.Fatalf("the running turn was not left to finish: %v, stops %d", err, stops)
	}
	if by, blocked := b.blockedLocalInput(start, b.host); !blocked || by != fence {
		t.Fatalf("the draining route still takes new turns: %+v, %v", by, blocked)
	}
	delete(r.running, start.ExecutionRequestID)
	ack, err := b.CloseWriter(ctx, fence, r.closeWriters)
	if err != nil || !ack.Matches(fence) || !slices.Contains(ack.ClosedWriters, start.ExecutionRequestID) {
		t.Fatalf("the finished turn did not close the route: %+v, %v", ack, err)
	}
}

// A turn of a retired model outlives the idle limit of its Work. The runtime keeps asking about the Work until the turn ends, then sends
// the complete account of the lease and repeats it until Core confirms: without it Core never opens the route of the successor.
func TestLocalWorkRetiredRouteIsAccountedAfterALongTurn(t *testing.T) {
	b, _, start, now := newLocalWorkFixture(t)
	ctx := t.Context()
	if _, err := b.Accept(ctx, start); err != nil {
		t.Fatal(err)
	}
	attempt := workleasev1.StatusRequest{Header: wire.V1(), Attempt: start.Attempt}
	if _, err := b.BeginWrite(ctx, attempt, 1, time.Time{}); err != nil {
		t.Fatal(err)
	}
	link := &settlingLink{}
	r := &LocalWorkRuntime{
		ledger: b, link: link, clock: b.clock, log: slog.New(slog.DiscardHandler), newID: func() (string, error) { return "settle-1", nil },
		targets:  map[workleasev1.WorkScope]*localTarget{start.Scope: {target: workleasev1.SyncTarget{Scope: start.Scope, ProducerSlotID: "slot-1"}, lastUsed: *now}},
		running:  map[string]context.CancelFunc{start.ExecutionRequestID: func() { t.Error("the turn was stopped") }},
		draining: map[workleasev1.WorkScope]bool{}, ledgers: map[string]workleasev1.ProducerCloseAck{},
	}
	fence := workleasev1.Close{
		Header: wire.V1(), OperationID: "route-succession", Scope: start.Scope, Host: b.host, Policy: workleasev1.RoutePolicy,
		PolicySubjectID: workleasev1.SuccessionSubject, OldGeneration: start.Scope.RouteEpoch, NewGeneration: start.Scope.RouteEpoch + 1,
		CloseMode: workleasev1.ProcessClosed,
	}
	if err := r.close(ctx, fence); err != nil {
		t.Fatal(err)
	}
	r.settle(ctx)
	if len(link.sent) != 0 {
		t.Fatalf("a running turn was accounted: %+v", link.sent)
	}

	*now = now.Add(2 * localTargetIdle)
	terminal := workleasev1.LocalTerminalV1{
		Header: wire.V1(), ExecutionRequestID: start.ExecutionRequestID, ReportRevision: 1,
		EndState: workleasev1.OutcomeUnknown, ObservedUsage: &workleasev1.Usage{},
	}
	if err := b.RecordTerminal(ctx, attempt, terminal); err != nil {
		t.Fatal(err)
	}
	delete(r.running, start.ExecutionRequestID)
	if targets := r.activeTargets(); len(targets) != 1 {
		t.Fatalf("the draining Work was forgotten: %+v", targets)
	}
	if err := r.close(ctx, fence); err != nil {
		t.Fatal(err)
	}
	r.settle(ctx)
	link.confirm = true
	r.settle(ctx)
	if len(link.sent) != 2 || link.sent[0].Digest != link.sent[1].Digest {
		t.Fatalf("an unconfirmed account was not repeated: %+v", link.sent)
	}
	if got := link.sent[1]; got.LeaseID != start.LeaseID || got.MaxDebits != 1 || len(got.Entries) != 1 || got.Producer.ProducerSlotID != "slot-1" {
		t.Fatalf("account of the lease: %+v", got)
	}
	r.settle(ctx)
	if len(link.sent) != 2 || len(r.draining) != 0 {
		t.Fatalf("a confirmed account is still kept: %d sent, draining %v", len(link.sent), r.draining)
	}
}

// settlingLink records the lease accounts of each settlement and confirms them only when told to.
type settlingLink struct {
	LocalLeaseLink
	sent    []workleasev1.LeaseClose
	confirm bool
}

func (l *settlingLink) SettleWorkLease(_ context.Context, req workleasev1.SettleRequest) (workleasev1.SettleResponse, error) {
	l.sent = append(l.sent, req.Closes...)
	out := workleasev1.SettleResponse{Header: wire.V1(), OperationID: req.OperationID, Host: req.Host, Reports: []workleasev1.ReportAck{}, Closes: []workleasev1.LeaseCloseAck{}}
	for _, c := range req.Closes {
		if l.confirm {
			out.Closes = append(out.Closes, workleasev1.LeaseCloseAck{
				LeaseID: c.LeaseID, Scope: c.Scope, OperationID: c.Producer.OperationID, BrokerInstance: req.Host.BrokerInstance, LedgerDigest: c.Digest,
			})
		}
	}
	return out, nil
}
