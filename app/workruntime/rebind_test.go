package workruntime

import (
	"context"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// TestRebindMovesTheWorkOnceAndStartsABaseline checks that the explicit move registers the work with Core, that a work
// the journal holds bound elsewhere starts a fresh baseline, and that a repeated call with the same command id returns
// its receipt as replayed without a second registration.
func TestRebindMovesTheWorkOnceAndStartsABaseline(t *testing.T) {
	ctx := context.Background()
	rg := newRig()
	rg.register(t)
	j := &fakeJournal{receipts: rg.st, state: workstate.ProjectionBoundElsewhere}
	p := &fakeProjector{}
	uc := NewRebind(rg.st, j, p)

	res, err := uc.Execute(ctx, RebindRequest{WorkID: testWork().ID, CommandID: "mv-1"})
	if err != nil || res.Receipt.Replayed || !res.Receipt.Applied || res.Receipt.CommandID != "mv-1" {
		t.Fatalf("first rebind: %+v, %v", res, err)
	}
	if p.rebinds != 1 || j.state != workstate.ProjectionBaseline {
		t.Fatalf("registrations %d, state %q; want one registration and the baseline state", p.rebinds, j.state)
	}

	again, err := uc.Execute(ctx, RebindRequest{WorkID: testWork().ID, CommandID: "mv-1"})
	if err != nil || !again.Receipt.Replayed {
		t.Fatalf("repeated rebind: %+v, %v", again, err)
	}
	if p.rebinds != 1 {
		t.Fatalf("a repeated rebind called Core again: %d registrations", p.rebinds)
	}
}

// TestRebindRefusesAnUnknownWorkBeforeCore checks that a work the computer does not hold is refused as unregistered
// before Core is called.
func TestRebindRefusesAnUnknownWorkBeforeCore(t *testing.T) {
	rg := newRig()
	p := &fakeProjector{}
	uc := NewRebind(rg.st, &fakeJournal{receipts: rg.st}, p)

	_, err := uc.Execute(context.Background(), RebindRequest{WorkID: "missing", CommandID: "mv-x"})
	if !errors.Is(err, workstate.ErrUnknownWork) || p.rebinds != 0 {
		t.Fatalf("unknown work: %v, registrations %d", err, p.rebinds)
	}
}

// TestRebindReturnsACoreRefusalAndWritesNoReceipt checks that a refusal of Core comes back as a *workstate.RefusedError
// and that the command leaves no receipt, so the same command can be made again.
func TestRebindReturnsACoreRefusalAndWritesNoReceipt(t *testing.T) {
	ctx := context.Background()
	rg := newRig()
	rg.register(t)
	j := &fakeJournal{receipts: rg.st}
	p := &fakeProjector{rebindErr: &workstate.RefusedError{Reason: "forbidden"}}
	uc := NewRebind(rg.st, j, p)

	_, err := uc.Execute(ctx, RebindRequest{WorkID: testWork().ID, CommandID: "mv-2"})
	var refused *workstate.RefusedError
	if !errors.As(err, &refused) || refused.Reason != "forbidden" {
		t.Fatalf("refusal: %v", err)
	}
	if _, done, err := j.Receipt(ctx, testWork().ID, "mv-2"); err != nil || done {
		t.Fatalf("a refused move left a receipt: done %v, err %v", done, err)
	}
}

// TestRebindRefusesACommandIDUsedForAnotherPayload checks that a command id the store holds for another command is a
// fingerprint mismatch, and that no registration is made for it.
func TestRebindRefusesACommandIDUsedForAnotherPayload(t *testing.T) {
	ctx := context.Background()
	rg := newRig()
	rg.register(t)
	if _, _, err := rg.st.Apply(ctx, testWork().ID, "mv-3", "fingerprint-of-another-command", noopTransition); err != nil {
		t.Fatalf("store another command: %v", err)
	}
	p := &fakeProjector{}
	uc := NewRebind(rg.st, &fakeJournal{receipts: rg.st}, p)

	_, err := uc.Execute(ctx, RebindRequest{WorkID: testWork().ID, CommandID: "mv-3"})
	if !errors.Is(err, workstate.ErrFingerprintMismatch) || p.rebinds != 0 {
		t.Fatalf("reused command id: %v, registrations %d", err, p.rebinds)
	}
}
