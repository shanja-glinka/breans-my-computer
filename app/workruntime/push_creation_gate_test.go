package workruntime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// fakeCreationMemos answers the creation memo of the work the test uses.
type fakeCreationMemos struct {
	memo  ports.CreationMemo
	known bool
}

func (m *fakeCreationMemos) CreationMemo(context.Context, string) (ports.CreationMemo, bool, error) {
	return m.memo, m.known, nil
}

// A work whose creation attempt is not registered yet is not pushed: Core refuses the journal of an unregistered work, and the
// refusal was a false warning of the first push. The first pass after the registration pushes the journal at once, without a tick.
func TestPushWaitsForTheRegistrationOfACreation(t *testing.T) {
	for _, state := range []string{ports.CreationOpen, ports.CreationAbandoned} {
		rg := newRig()
		j := &fakeJournal{events: eventsWithPayload(3, 0), receipts: rg.st}
		p := &fakeProjector{}
		memos := &fakeCreationMemos{memo: ports.CreationMemo{Attempt: 1, State: state}, known: true}
		push := NewPushEvents(rg.st, j, rg.registrar, p).WithCreationMemo(memos)
		out, err := push.Execute(context.Background(), testWork().ID)
		if err != nil || out.Blocked || out.Remote != nil || len(p.batches) != 0 || j.pushed != 0 {
			t.Fatalf("%s: the journal was pushed before the registration: out %+v, error %v, batches %d, pushed %d", state, out, err, len(p.batches), j.pushed)
		}
		memos.memo.State = ports.CreationRegistered
		if _, err := push.Execute(context.Background(), testWork().ID); err != nil {
			t.Fatal(err)
		}
		if len(p.batches) != 1 || len(p.batches[0]) != 3 || j.pushed != 3 {
			t.Fatalf("%s: after the registration batches %d, pushed %d; want one batch of 3 at once", state, len(p.batches), j.pushed)
		}
	}
}

// A work with no creation memo is pushed as before: the gate holds only the works of a creation attempt.
func TestPushOfAWorkWithoutACreationMemoIsUnchanged(t *testing.T) {
	rg := newRig()
	j := &fakeJournal{events: eventsWithPayload(2, 0), receipts: rg.st}
	p := &fakeProjector{}
	memos := &fakeCreationMemos{known: false}
	if _, err := NewPushEvents(rg.st, j, rg.registrar, p).WithCreationMemo(memos).Execute(context.Background(), testWork().ID); err != nil {
		t.Fatal(err)
	}
	if len(p.batches) != 1 || j.pushed != 2 {
		t.Fatalf("batches %d, pushed %d; want the journal pushed", len(p.batches), j.pushed)
	}
}

type lostRegistrationReply struct {
	committed       string
	calls           int
	checks          int
	unavailable     bool
	staleGeneration bool
}

func (r *lostRegistrationReply) Register(_ context.Context, w work.Work) error {
	r.calls++
	if r.committed == "" {
		r.committed = w.ID
		return errors.New("registration response lost after Core committed")
	}
	if r.unavailable || r.committed != w.ID {
		return errors.New("Core did not confirm the same Work")
	}
	r.staleGeneration = false
	return nil
}

type registrationConfirmation struct {
	*fakeProjector
	core *lostRegistrationReply
}

func (p registrationConfirmation) PushEvents(ctx context.Context, workID string, batch []workstate.JournalEvent) (workstate.PushAnswer, error) {
	if len(batch) == 0 {
		p.core.checks++
		if p.core.unavailable || p.core.committed != workID {
			return workstate.PushAnswer{}, errors.New("Core did not confirm the same Work")
		}
		if p.core.staleGeneration {
			return workstate.PushAnswer{}, workstate.ErrBindingMismatch
		}
		return workstate.PushAnswer{}, nil
	}
	return p.fakeProjector.PushEvents(ctx, workID, batch)
}

func TestPushRecoversALostRegistrationReplyAfterRestartWithBackoff(t *testing.T) {
	r := newRig()
	r.register(t)
	ctx := t.Context()
	memo := newMemMemo()
	if _, err := memo.BeginCreation(ctx, testWorkID, 1, testWork().ConfigRevision, true); err != nil {
		t.Fatal(err)
	}
	core := &lostRegistrationReply{}
	err := NewCreationRegistrar(core, memo, memo).Register(ctx, testWork())
	if err == nil || core.committed != testWorkID {
		t.Fatalf("the direct registration did not lose its reply after committing: %v", err)
	}
	j := &fakeJournal{events: eventsWithPayload(3, 0), receipts: r.st}
	p := &fakeProjector{}
	clock := &stepClock{now: time.Unix(1, 0)}
	push := NewPushEvents(r.st, j, NewCreationRegistrar(core, memo, memo), registrationConfirmation{p, core}).WithCreationReconciliation(memo, clock)
	core.unavailable = true
	for range 2 {
		if _, err := push.Execute(ctx, testWorkID); err != nil {
			t.Fatal(err)
		}
	}
	if core.calls != 1 || core.checks != 1 || len(p.batches) != 0 {
		t.Fatalf("push ignored the gate or backoff: %d Core calls, %v batches", core.calls, p.batches)
	}
	core.unavailable = false
	clock.now = clock.now.Add(time.Second)
	if _, err := push.Execute(ctx, testWorkID); err != nil {
		t.Fatal(err)
	}
	got, _, err := memo.CreationMemo(ctx, testWorkID)
	if err != nil || got.State != ports.CreationRegistered || j.pushed != 3 || core.calls != 2 || core.checks != 2 {
		t.Fatalf("reconciliation after restart: memo %+v, pushed %d, calls %d, err %v", got, j.pushed, core.calls, err)
	}
}

func TestPushCannotRegisterAnOpenCreationThatCoreHasNotCommitted(t *testing.T) {
	r := newRig()
	r.register(t)
	ctx := t.Context()
	memo := newMemMemo()
	if _, err := memo.BeginCreation(ctx, testWorkID, 1, testWork().ConfigRevision, true); err != nil {
		t.Fatal(err)
	}
	core := &lostRegistrationReply{}
	p := &fakeProjector{}
	reg := NewCreationRegistrar(core, memo, memo)
	j := &fakeJournal{events: eventsWithPayload(3, 0), receipts: r.st}
	push := NewPushEvents(r.st, j, reg, registrationConfirmation{p, core}).WithCreationReconciliation(memo, fixedClock{})
	out, err := push.Execute(ctx, testWorkID)
	if err != nil || out.Remote != nil || core.checks != 1 ||
		core.calls != 0 || core.committed != "" || len(p.batches) != 0 {
		t.Fatalf("reconciliation sent an unregistered Work: %+v, %v, Core %+v", out, err, core)
	}
}

func TestPushRefreshesGenerationOnlyAfterCoreConfirmsTheWork(t *testing.T) {
	r := newRig()
	r.register(t)
	ctx := t.Context()
	memo := newMemMemo()
	if _, err := memo.BeginCreation(ctx, testWorkID, 1, testWork().ConfigRevision, true); err != nil {
		t.Fatal(err)
	}
	core := &lostRegistrationReply{committed: testWorkID, staleGeneration: true}
	p := &fakeProjector{}
	reg := NewCreationRegistrar(core, memo, memo)
	j := &fakeJournal{events: eventsWithPayload(3, 0), receipts: r.st}
	push := NewPushEvents(r.st, j, reg, registrationConfirmation{p, core}).WithCreationReconciliation(memo, fixedClock{})
	out, err := push.Execute(ctx, testWorkID)
	if err != nil || out.Remote != nil || core.checks != 1 ||
		core.calls != 1 || core.staleGeneration || j.pushed != 3 {
		t.Fatalf("reconciliation with a stale binding generation: %+v, %v, Core %+v, cursor %d", out, err, core, j.pushed)
	}
}

type rebindCreationStore struct {
	*memStore
	*memMemo
}

func TestAbandonedWorkPushResumesOnlyAfterRebind(t *testing.T) {
	ctx := t.Context()
	r := newRig()
	r.register(t)
	store := &rebindCreationStore{memStore: r.st, memMemo: newMemMemo()}
	if _, err := store.BeginCreation(ctx, testWorkID, 1, testWork().ConfigRevision, true); err != nil {
		t.Fatal(err)
	}
	if err := store.AbandonCreation(ctx, testWorkID, 1); err != nil {
		t.Fatal(err)
	}
	j := &fakeJournal{events: eventsWithPayload(3, 0), receipts: r.st}
	p := &fakeProjector{rebindErr: errors.New("Core rejected the move")}
	push := NewPushEvents(store, j, r.registrar, p).WithCreationMemo(store)
	rebind := NewRebind(store, j, p)
	req := RebindRequest{WorkID: testWorkID, CommandID: "confirmed-move"}
	if _, err := rebind.Execute(ctx, req); err == nil {
		t.Fatal("a refused move returned success")
	}
	_, err := push.Execute(ctx, testWorkID)
	if err != nil || len(p.batches) != 0 {
		t.Fatalf("the abandoned work pushed before the move: %v, %v", p.batches, err)
	}
	p.rebindErr = nil
	if _, err := rebind.Execute(ctx, req); err != nil {
		t.Fatal(err)
	}
	got, _, err := store.CreationMemo(ctx, testWorkID)
	if err != nil || got.State != ports.CreationRegistered || j.state != workstate.ProjectionBaseline {
		t.Fatalf("confirmed rebind has memo %+v and projection %q: %v", got, j.state, err)
	}
	_, err = push.Execute(ctx, testWorkID)
	if err != nil || len(p.batches) == 0 {
		t.Fatalf("confirmed rebind did not push: %v, %v", p.batches, err)
	}
}
