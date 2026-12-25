package workruntime

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// fakeJournal holds the journal of a work for the push tests. Receipts are read from the store of the rig.
type fakeJournal struct {
	events    []workstate.JournalEvent
	pushed    int64
	state     string
	baselines int
	receipts  *memStore
}

// Projection returns the position and the state the fake holds.
func (j *fakeJournal) Projection(_ context.Context, _ string) (workstate.ProjectionStatus, error) {
	return workstate.ProjectionStatus{PushedSeq: j.pushed, State: j.state}, nil
}

// SetPushedSeq stores the position.
func (j *fakeJournal) SetPushedSeq(_ context.Context, _ string, seq int64) error {
	j.pushed = seq
	return nil
}

// SetProjectionState stores the state.
func (j *fakeJournal) SetProjectionState(_ context.Context, _, state string) error {
	j.state = state
	return nil
}

// JournalEvents returns up to limit events with seq at least from.
func (j *fakeJournal) JournalEvents(_ context.Context, _ string, from int64, limit int) ([]workstate.JournalEvent, error) {
	var out []workstate.JournalEvent
	for _, e := range j.events {
		if e.Seq >= from && len(out) < limit {
			out = append(out, e)
		}
	}
	return out, nil
}

// Tail returns the sequence of the last event the fake holds, or 0 when it holds none.
func (j *fakeJournal) Tail(_ context.Context, _ string) (int64, error) {
	if n := len(j.events); n > 0 {
		return j.events[n-1].Seq, nil
	}
	return 0, nil
}

// WriteBaseline appends a framed baseline after the events the fake holds, clears the baseline state as the store
// does, and returns the sequence of baseline_start.
func (j *fakeJournal) WriteBaseline(_ context.Context, _ string) (int64, error) {
	j.baselines++
	start := int64(len(j.events)) + 1
	j.events = append(j.events,
		workstate.JournalEvent{Seq: start, Kind: workbridgev1.EventBaselineStart, Origin: "system", Payload: []byte(`{}`), Digest: "d"},
		workstate.JournalEvent{Seq: start + 1, Kind: "baseline_snapshot", Origin: "system", Payload: []byte(`{}`), Digest: "d"},
		workstate.JournalEvent{Seq: start + 2, Kind: workbridgev1.EventBaselineEnd, Origin: "system", Payload: []byte(`{}`), Digest: "d"},
	)
	if j.state == workstate.ProjectionBaseline {
		j.state = workstate.ProjectionNone
	}
	return start, nil
}

// Receipt reads the receipts of the store of the rig.
func (j *fakeJournal) Receipt(_ context.Context, workID, commandID string) (workstate.Receipt, bool, error) {
	rec, ok := j.receipts.receipts[receiptKey(workID, commandID)]
	return rec, ok, nil
}

// pushReply is one scripted answer of the fake projector.
type pushReply struct {
	ans workstate.PushAnswer
	err error
}

// fakeProjector records the batches it is sent and answers with the scripted replies, then with the last sequence of
// each batch (or keepAlive for an empty batch). It also holds the site commands it leases and records the acks.
type fakeProjector struct {
	batches   [][]workstate.JournalEvent
	replies   []pushReply
	keepAlive int64
	leased    []workstate.SiteCommand
	acks      []workstate.CommandAck
	ackErr    error
	rebinds   int
	rebindErr error
}

// PushEvents records the batch and answers it.
func (p *fakeProjector) PushEvents(_ context.Context, _ string, events []workstate.JournalEvent) (workstate.PushAnswer, error) {
	p.batches = append(p.batches, slices.Clone(events))
	if len(p.replies) > 0 {
		r := p.replies[0]
		p.replies = p.replies[1:]
		return r.ans, r.err
	}
	if n := len(events); n > 0 {
		return workstate.PushAnswer{ConfirmedSeq: events[n-1].Seq}, nil
	}
	return workstate.PushAnswer{ConfirmedSeq: p.keepAlive}, nil
}

// PollCommands hands out the leased commands once.
func (p *fakeProjector) PollCommands(_ context.Context, _ int) ([]workstate.SiteCommand, error) {
	out := p.leased
	p.leased = nil
	return out, nil
}

// AckCommand records the acknowledgement.
func (p *fakeProjector) AckCommand(_ context.Context, ack workstate.CommandAck) error {
	p.acks = append(p.acks, ack)
	return p.ackErr
}

// Rebind counts the rebinds.
func (p *fakeProjector) Rebind(_ context.Context, _ work.Work) error {
	p.rebinds++
	return p.rebindErr
}

// eventsWithPayload returns n events with seq 1 to n, each with a payload, except that events below noPayloadBelow
// have none, as a journal written before the projection payload has.
func eventsWithPayload(n int, noPayloadBelow int64) []workstate.JournalEvent {
	out := make([]workstate.JournalEvent, 0, n)
	for i := 1; i <= n; i++ {
		e := workstate.JournalEvent{Seq: int64(i), Kind: "message_accepted", Origin: "human", At: "t", Digest: "d", Payload: []byte(`{"items":[]}`)}
		if int64(i) < noPayloadBelow {
			e.Payload = nil
		}
		out = append(out, e)
	}
	return out
}

// TestPushSendsOneBatchAndAdvancesTheConfirmedPosition checks the plain path: consecutive events from the position
// after the last confirmed one go out in one batch, and the confirmed position is stored.
func TestPushSendsOneBatchAndAdvancesTheConfirmedPosition(t *testing.T) {
	rg := newRig()
	j := &fakeJournal{events: eventsWithPayload(3, 0), receipts: rg.st}
	p := &fakeProjector{}
	out, err := NewPushEvents(rg.st, j, rg.registrar, p).Execute(context.Background(), testWork().ID)
	if err != nil || out.Blocked || out.Remote != nil {
		t.Fatalf("execute: %+v, %v", out, err)
	}
	if len(p.batches) != 1 || len(p.batches[0]) != 3 || j.pushed != 3 {
		t.Fatalf("batches %d, pushed %d", len(p.batches), j.pushed)
	}
}

// TestPushKeepAliveSendsAnEmptyBatchWhenNothingIsNew checks that a push with nothing new is an empty batch, which
// Core answers with its confirmed position.
func TestPushKeepAliveSendsAnEmptyBatchWhenNothingIsNew(t *testing.T) {
	rg := newRig()
	j := &fakeJournal{events: eventsWithPayload(2, 0), pushed: 2, receipts: rg.st}
	p := &fakeProjector{keepAlive: 2}
	if _, err := NewPushEvents(rg.st, j, rg.registrar, p).Execute(context.Background(), testWork().ID); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(p.batches) != 1 || len(p.batches[0]) != 0 || j.pushed != 2 {
		t.Fatalf("keep-alive batches %v, pushed %d", p.batches, j.pushed)
	}
}

// TestPushWritesABaselineBeforeEventsWithoutPayload checks that a journal whose first events predate the payload is
// not pushed from those events: a baseline is written, and the push starts at its baseline_start.
func TestPushWritesABaselineBeforeEventsWithoutPayload(t *testing.T) {
	rg := newRig()
	j := &fakeJournal{events: eventsWithPayload(3, 3), receipts: rg.st}
	p := &fakeProjector{}
	if _, err := NewPushEvents(rg.st, j, rg.registrar, p).Execute(context.Background(), testWork().ID); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if j.baselines != 1 || len(p.batches) == 0 || p.batches[0][0].Seq != 4 {
		t.Fatalf("baselines %d, batches %+v", j.baselines, p.batches)
	}
	for _, b := range p.batches {
		for _, e := range b {
			if len(e.Payload) == 0 {
				t.Fatalf("an event without payload was pushed: seq %d", e.Seq)
			}
		}
	}
}

// TestPushResyncRewindsToTheRequestedSequence checks that Core's resync position restarts the push from that event.
func TestPushResyncRewindsToTheRequestedSequence(t *testing.T) {
	rg := newRig()
	j := &fakeJournal{events: eventsWithPayload(4, 0), receipts: rg.st}
	p := &fakeProjector{replies: []pushReply{{ans: workstate.PushAnswer{ConfirmedSeq: 1, ResyncFrom: 3}}}}
	if _, err := NewPushEvents(rg.st, j, rg.registrar, p).Execute(context.Background(), testWork().ID); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(p.batches) != 2 || p.batches[1][0].Seq != 3 || j.pushed != 4 {
		t.Fatalf("batches after resync: %d, pushed %d", len(p.batches), j.pushed)
	}
}

// TestPushResyncToAHeldEventRewindsWithoutABaseline checks that a resync to an event the journal holds with its payload
// makes the push continue from that event, and writes no baseline.
func TestPushResyncToAHeldEventRewindsWithoutABaseline(t *testing.T) {
	rg := newRig()
	j := &fakeJournal{events: eventsWithPayload(2, 0), receipts: rg.st}
	p := &fakeProjector{replies: []pushReply{{ans: workstate.PushAnswer{ResyncFrom: 1}}}}
	if _, err := NewPushEvents(rg.st, j, rg.registrar, p).Execute(context.Background(), testWork().ID); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if j.baselines != 0 || len(p.batches) != 2 || p.batches[1][0].Seq != 1 || j.pushed != 2 {
		t.Fatalf("baselines %d, batches %d, pushed %d: the push did not rewind to the held event", j.baselines, len(p.batches), j.pushed)
	}
}

// TestPushResyncRewindsFromTheTailWithoutABaseline is the scenario of review B3b-machine F2: the local journal reaches
// seq 150 and its push position is 100, Core confirmed 90 and asks for 91. The push goes on from 91 with no baseline,
// so a resync that Core keeps answering cannot append a baseline on every pass.
func TestPushResyncRewindsFromTheTailWithoutABaseline(t *testing.T) {
	rg := newRig()
	j := &fakeJournal{events: eventsWithPayload(150, 0), pushed: 100, receipts: rg.st}
	p := &fakeProjector{replies: []pushReply{{ans: workstate.PushAnswer{ConfirmedSeq: 90, ResyncFrom: 91}}}}
	if _, err := NewPushEvents(rg.st, j, rg.registrar, p).Execute(context.Background(), testWork().ID); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if j.baselines != 0 {
		t.Fatalf("baselines %d, want none for a held event", j.baselines)
	}
	if len(p.batches) != 2 || p.batches[0][0].Seq != 101 || p.batches[1][0].Seq != 91 || len(p.batches[1]) != 60 {
		t.Fatalf("batches: %d, first from %d, second from %d with %d events; want 2 batches from 101 and 91",
			len(p.batches), p.batches[0][0].Seq, p.batches[1][0].Seq, len(p.batches[1]))
	}
	if j.pushed != 150 {
		t.Fatalf("pushed %d, want 150", j.pushed)
	}
}

// TestPushResyncToAnEventWithoutPayloadWritesABaseline checks that a resync to an event written before the payload
// existed is answered with a baseline, because only a baseline can carry that state.
func TestPushResyncToAnEventWithoutPayloadWritesABaseline(t *testing.T) {
	rg := newRig()
	events := eventsWithPayload(3, 0)
	events[0].Payload = nil // seq 1 was written before the payload existed; the push continues from seq 2
	j := &fakeJournal{events: events, pushed: 1, receipts: rg.st}
	p := &fakeProjector{replies: []pushReply{{ans: workstate.PushAnswer{ConfirmedSeq: 0, ResyncFrom: 1}}}}
	if _, err := NewPushEvents(rg.st, j, rg.registrar, p).Execute(context.Background(), testWork().ID); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if j.baselines != 1 {
		t.Fatalf("baselines %d, want 1 for an event without payload", j.baselines)
	}
}

// TestPushResyncToAnUnheldEventWritesABaseline checks that a resync to the position after the journal's tail, which
// holds no event, is answered with a baseline.
func TestPushResyncToAnUnheldEventWritesABaseline(t *testing.T) {
	rg := newRig()
	j := &fakeJournal{events: eventsWithPayload(2, 0), pushed: 2, receipts: rg.st}
	p := &fakeProjector{replies: []pushReply{{ans: workstate.PushAnswer{ConfirmedSeq: 0, ResyncFrom: 3}}}}
	if _, err := NewPushEvents(rg.st, j, rg.registrar, p).Execute(context.Background(), testWork().ID); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if j.baselines != 1 {
		t.Fatalf("baselines %d, want 1 for an event the journal does not hold", j.baselines)
	}
}

// TestPushMalformedCursorIsARemoteFailure checks review B3b-machine F10: a confirmed or resync position outside the
// journal is a remote failure, returned before any local state changes, so the pass is not fatal and the next pass
// pushes the journal normally.
func TestPushMalformedCursorIsARemoteFailure(t *testing.T) {
	cases := map[string]workstate.PushAnswer{
		"negative confirmed": {ConfirmedSeq: -1},
		"confirmed beyond":   {ConfirmedSeq: 4},
		"negative resync":    {ResyncFrom: -1},
		"resync beyond":      {ResyncFrom: 5},
	}
	for name, bad := range cases {
		t.Run(name, func(t *testing.T) {
			rg := newRig()
			j := &fakeJournal{events: eventsWithPayload(3, 0), receipts: rg.st}
			p := &fakeProjector{replies: []pushReply{{ans: bad}}}
			uc := NewPushEvents(rg.st, j, rg.registrar, p)
			out, err := uc.Execute(context.Background(), testWork().ID)
			if err != nil || out.Remote == nil || out.Blocked {
				t.Fatalf("execute: %+v, %v; want a remote failure", out, err)
			}
			if j.pushed != 0 || j.baselines != 0 {
				t.Fatalf("local state changed on a malformed answer: pushed %d, baselines %d", j.pushed, j.baselines)
			}
			if _, err := uc.Execute(context.Background(), testWork().ID); err != nil || j.pushed != 3 {
				t.Fatalf("the next pass did not push: pushed %d, %v", j.pushed, err)
			}
		})
	}
}

// TestPushBindingMismatchRegistersAgainAndContinues checks that a binding mismatch registers the work again for this
// host and that the same batch is sent after the registration.
func TestPushBindingMismatchRegistersAgainAndContinues(t *testing.T) {
	rg := newRig()
	rg.register(t)
	rg.registrar.registered = nil
	j := &fakeJournal{events: eventsWithPayload(2, 0), receipts: rg.st}
	p := &fakeProjector{replies: []pushReply{{err: workstate.ErrBindingMismatch}}}
	out, err := NewPushEvents(rg.st, j, rg.registrar, p).Execute(context.Background(), testWork().ID)
	if err != nil || out.Remote != nil {
		t.Fatalf("execute: %+v, %v", out, err)
	}
	if len(rg.registrar.registered) != 1 || len(p.batches) != 2 || j.pushed != 2 {
		t.Fatalf("registrations %v, batches %d, pushed %d", rg.registrar.registered, len(p.batches), j.pushed)
	}
}

// TestPushBoundElsewhereStopsThePush checks that a work bound to another host is blocked and recorded, and that a
// later pass sends nothing for it.
func TestPushBoundElsewhereStopsThePush(t *testing.T) {
	rg := newRig()
	j := &fakeJournal{events: eventsWithPayload(2, 0), receipts: rg.st}
	p := &fakeProjector{replies: []pushReply{{err: workstate.ErrBoundElsewhere}}}
	uc := NewPushEvents(rg.st, j, rg.registrar, p)
	out, err := uc.Execute(context.Background(), testWork().ID)
	if err != nil || !out.Blocked || j.state != workstate.ProjectionBoundElsewhere {
		t.Fatalf("execute: %+v, %v, state %q", out, err, j.state)
	}
	if _, err := uc.Execute(context.Background(), testWork().ID); err != nil || len(p.batches) != 1 {
		t.Fatalf("a blocked work was pushed again: %d batches, %v", len(p.batches), err)
	}
}

// TestPushTransportFailureIsRetriedOnTheNextPass checks that a failed call leaves the position as it was and returns
// the failure as a remote one, and that the next pass sends the events again.
func TestPushTransportFailureIsRetriedOnTheNextPass(t *testing.T) {
	rg := newRig()
	j := &fakeJournal{events: eventsWithPayload(2, 0), receipts: rg.st}
	p := &fakeProjector{replies: []pushReply{{err: errors.New("connection refused")}}}
	uc := NewPushEvents(rg.st, j, rg.registrar, p)
	out, err := uc.Execute(context.Background(), testWork().ID)
	if err != nil || out.Remote == nil || j.pushed != 0 {
		t.Fatalf("execute: %+v, %v, pushed %d", out, err, j.pushed)
	}
	if _, err := uc.Execute(context.Background(), testWork().ID); err != nil || j.pushed != 2 {
		t.Fatalf("retry: pushed %d, %v", j.pushed, err)
	}
}

// TestTakeBatchBoundsCountAndEncodedBytes checks the batch bounds: at most workbridgev1.MaxBatchEvents events, an
// encoded body within workbridgev1.MaxBatchBytes, and a single event larger than the bound goes alone.
func TestTakeBatchBoundsCountAndEncodedBytes(t *testing.T) {
	many := eventsWithPayload(100, 0)
	got, err := takeBatch(many)
	if err != nil || len(got) != workbridgev1.MaxBatchEvents {
		t.Fatalf("count bound: %d events, %v", len(got), err)
	}

	big := `{"text":"` + strings.Repeat("a", 300<<10) + `"}`
	bulky := make([]workstate.JournalEvent, 4)
	for i := range bulky {
		bulky[i] = workstate.JournalEvent{Seq: int64(i + 1), Kind: "message_accepted", Origin: "human", At: "t", Digest: "d", Payload: []byte(big)}
	}
	got, err = takeBatch(bulky)
	if err != nil || len(got) != 3 {
		t.Fatalf("byte bound: %d events of 300 KiB, %v; want 3", len(got), err)
	}

	alone := []workstate.JournalEvent{
		{Seq: 1, Kind: "message_accepted", Origin: "human", At: "t", Digest: "d", Payload: []byte(`{"text":"` + strings.Repeat("b", workbridgev1.MaxBatchBytes) + `"}`)},
		{Seq: 2, Kind: "message_accepted", Origin: "human", At: "t", Digest: "d", Payload: []byte(`{}`)},
	}
	got, err = takeBatch(alone)
	if err != nil || len(got) != 1 || got[0].Seq != 1 {
		t.Fatalf("oversized event: %d events, %v; want the first alone", len(got), err)
	}
}

// TestPushNeedBaselineWritesABaseline checks that Core's explicit request for a baseline (a new epoch) writes one,
// whatever position the answer names.
func TestPushNeedBaselineWritesABaseline(t *testing.T) {
	rg := newRig()
	j := &fakeJournal{events: eventsWithPayload(3, 0), receipts: rg.st}
	p := &fakeProjector{replies: []pushReply{{ans: workstate.PushAnswer{ConfirmedSeq: 2, NeedBaseline: true}}}}
	if _, err := NewPushEvents(rg.st, j, rg.registrar, p).Execute(context.Background(), testWork().ID); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if j.baselines != 1 {
		t.Fatalf("baselines %d, want 1", j.baselines)
	}
}

type journalCheckpointProjector struct {
	fakeProjector
}

func (p *journalCheckpointProjector) PushEvents(ctx context.Context, workID string, batch []workstate.JournalEvent) (workstate.PushAnswer, error) {
	ans, err := p.fakeProjector.PushEvents(ctx, workID, batch)
	ans.AwaitingJournalCheckpoint = len(batch) > 0
	return ans, err
}

func TestPushEventsSendsCheckpointAfterDrainingBoundedBatches(t *testing.T) {
	r := newRig()
	total := workbridgev1.MaxBatchEvents + 1
	j := &fakeJournal{events: eventsWithPayload(total, 0), receipts: r.st}
	p := &journalCheckpointProjector{}
	p.keepAlive = int64(total)
	out, err := NewPushEvents(r.st, j, r.registrar, p).Execute(t.Context(), testWork().ID)
	if err != nil || out.Remote != nil || len(p.batches) != 3 || len(p.batches[0]) != workbridgev1.MaxBatchEvents ||
		len(p.batches[1]) != 1 || len(p.batches[2]) != 0 || j.pushed != int64(total) {
		t.Fatalf("expected bounded pushes followed by the empty checkpoint: batches=%v confirmed=%d result=%+v err=%v", p.batches, j.pushed, out, err)
	}
}
