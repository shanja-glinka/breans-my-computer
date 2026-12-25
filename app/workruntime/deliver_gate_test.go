package workruntime

import (
	"context"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// shutGate is a folder gate that admits nothing.
type shutGate struct{}

func (shutGate) CheckFolder(context.Context, string) error { return errors.New("the copy is released") }

type checkingFolder func(context.Context, string) error

func (f checkingFolder) CheckFolder(ctx context.Context, id string) error { return f(ctx, id) }

// TestTheClosedFolderHoldsTheTurnsOfMembersAndNotOfTheCooperator checks that a request of a member of the team waits in the outbox
// while the gate refuses, and that the turn of the cooperator, who has no folder, is delivered.
func TestTheClosedFolderHoldsTheTurnsOfMembersAndNotOfTheCooperator(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	execID := r.execID(t)
	r.deliver.WithGate(shutGate{})

	res, err := r.deliver.Execute(context.Background())
	if err != nil || res.Acked != 0 || len(r.exec.started) != 0 {
		t.Fatalf("a member's turn must wait for the folder: acked=%d started=%v err=%v", res.Acked, r.exec.started, err)
	}
	if len(r.pending(t)) != 1 {
		t.Fatal("the request stays in the outbox")
	}

	// The same attempt now belongs to a cooperator: the folder is no condition of its delivery.
	st := r.st.states[testWorkID]
	att := -1
	for i := range st.Attempts {
		if st.Attempts[i].ExecutionRequestID == execID {
			att = i
		}
	}
	for i := range st.Work.Participants {
		if st.Work.Participants[i].ID == st.Attempts[att].ParticipantID {
			st.Work.Participants[i].Kind = work.ParticipantCooperator
		}
	}
	r.st.states[testWorkID] = st
	if st.AttemptNeedsFolder(execID) {
		t.Fatal("a cooperator's attempt needs no folder")
	}
	res, err = r.deliver.Execute(context.Background())
	if err != nil || res.Acked != 1 || len(r.exec.started) != 1 || r.exec.started[0] != execID {
		t.Fatalf("a cooperator's turn is delivered: acked=%d started=%v err=%v", res.Acked, r.exec.started, err)
	}
}

func TestStopCommittedDuringFolderCheckCancelsWithoutStarting(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	execID := r.execID(t)
	checked := false
	r.deliver.WithGate(checkingFolder(func(_ context.Context, id string) error {
		if id != testWorkID || checked {
			t.Fatalf("unexpected folder check for %s", id)
		}
		checked = true
		stop, err := r.command(t, "stop-1", "owner", threadcore.OriginHuman, work.StopInput{ItemID: "item-1", ActorID: "owner"})
		if err != nil || !stop.Receipt.Applied {
			t.Fatalf("stop during folder check: %+v, %v", stop.Receipt, err)
		}
		return nil
	}))
	res, err := r.deliver.Execute(t.Context())
	if err != nil || len(res.Failed) != 0 || !checked {
		t.Fatalf("delivery: %+v, %v, checked=%v", res, err, checked)
	}
	if len(r.exec.started) != 0 || len(r.exec.cancelled) == 0 || r.exec.cancelled[0] != execID {
		t.Fatalf("started %v, cancelled %v, want only cancellation of %s", r.exec.started, r.exec.cancelled, execID)
	}
}

func TestUnreadableWorkWithClosedFolderStillDeliversItsRegistration(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	execID := r.execID(t)
	r.box.add(testWorkID, []work.Outgoing{{Kind: outgoingRegister}})
	registered := len(r.registrar.registered)
	st := &failingStore{memStore: r.st, failLoads: 1}
	uc := NewDeliver(st, r.box, r.registrar, r.exec, r.results).WithGate(shutGate{})
	res, err := uc.Execute(t.Context())
	if err != nil || len(res.Failed) != 0 || res.Acked != 1 {
		t.Fatalf("delivery: %+v, %v, want only the registration acknowledged", res, err)
	}
	pending := r.pending(t)
	if len(r.exec.started) != 0 || len(pending) != 1 || pending[0].Outgoing.ExecutionRequestID != execID {
		t.Fatalf("started %v, pending %+v, want only %s pending", r.exec.started, pending, execID)
	}
	if len(r.registrar.registered) != registered+1 || r.registrar.registered[registered] != testWorkID {
		t.Fatalf("registration did not pass the held execute: %v", r.registrar.registered)
	}
}

// preparingGate admits the folder and prepares it as told.
type preparingGate struct {
	waiting bool
	detail  string
}

func (*preparingGate) CheckFolder(context.Context, string) error { return nil }

func (g *preparingGate) PrepareFolder(context.Context, string) (waiting bool, detail string) {
	return g.waiting, g.detail
}

// TestATurnWaitsForTheDependenciesAndGoesWithoutThem is D-223 item 1: while the copy is prepared the request stays in the outbox and
// the owner reads that; a preparation that failed holds no turn, and its cause stays in the work while the turn runs.
func TestATurnWaitsForTheDependenciesAndGoesWithoutThem(t *testing.T) {
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build")
	r.schedule(t)
	gate := &preparingGate{waiting: true, detail: HoldProjectPreparing}
	r.deliver.WithGate(gate)
	for range 2 {
		res, err := r.deliver.Execute(context.Background())
		if err != nil || res.Acked != 0 || len(res.Failed) != 0 || len(r.exec.started) != 0 {
			t.Fatalf("the turn does not wait: %+v started=%v err=%v", res, r.exec.started, err)
		}
	}
	if got := r.item(t, "item-1").WaitDetail; got != HoldProjectPreparing || holdReceipts(r) != 1 {
		t.Fatalf("the owner reads %q, %d holds", got, holdReceipts(r))
	}
	gate.waiting, gate.detail = false, HoldProjectUnprepared+"no_npm"
	if res, err := r.deliver.Execute(context.Background()); err != nil || res.Acked != 1 || len(r.exec.started) != 1 {
		t.Fatalf("the turn does not go: %+v started=%v err=%v", res, r.exec.started, err)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemRunning || it.WaitDetail != "project_unprepared:no_npm" {
		t.Fatalf("the running turn: %+v", it)
	}
}
