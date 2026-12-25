package worksqlite_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The registration of a creation attempt wakes the journal pushes at once: the push of a work waits for this mark, and the memo is
// not a journal commit that would wake it.
func TestRegisteredCreationWakesThePushes(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	begun, err := store.BeginCreation(ctx, workID, 1, "rev-1", false)
	if err != nil || !begun {
		t.Fatalf("begin 1: begun=%v err=%v", begun, err)
	}
	pushes := store.PushChanges()
	if err := store.AbandonCreation(ctx, workID, 1); err != nil {
		t.Fatal(err)
	}
	if err := store.RegisteredCreation(ctx, workID, 1); err != nil {
		t.Fatal(err)
	}
	if !notified(pushes) {
		t.Fatal("the registration of a creation attempt did not wake the journal pushes")
	}
}

type creationCore struct {
	workstate.Projector
	id, revision string
	pushed       int64
	commits      int
}

func (c *creationCore) Register(_ context.Context, w work.Work) error {
	if c.commits == 0 {
		c.id, c.revision, c.commits = w.ID, w.ConfigRevision, 1
		return errors.New("connection lost after Core committed the creation")
	}
	if w.ID != c.id || w.ConfigRevision != c.revision {
		return errors.New("registration replay names another Work or revision")
	}
	return nil
}

func (c *creationCore) PushEvents(_ context.Context, id string, events []workstate.JournalEvent) (workstate.PushAnswer, error) {
	if c.id == "" || c.id != id {
		return workstate.PushAnswer{}, errors.New("push before Core registered the Work")
	}
	if len(events) > 0 {
		c.pushed = events[len(events)-1].Seq
	}
	return workstate.PushAnswer{ConfirmedSeq: c.pushed}, nil
}

func (c *creationCore) Rebind(_ context.Context, w work.Work) error {
	if c.id != w.ID || c.revision != w.ConfigRevision {
		return errors.New("move names another registered Work")
	}
	return nil
}

func TestPushReconcilesCommittedRegistrationAfterSQLiteRestart(t *testing.T) {
	ctx := t.Context()
	dir := dataDir(t)
	store := openStore(t, dir)
	st := sampleState()
	if _, _, err := store.Apply(ctx, workID, "seed", "seed", fixedTransition(st, sampleEvents(), nil)); err != nil {
		t.Fatal(err)
	}
	begun, err := store.BeginCreation(ctx, workID, 1, st.Work.ConfigRevision, true)
	if !begun || err != nil {
		t.Fatalf("begin creation: %v, %v", begun, err)
	}
	core := &creationCore{}
	err = workruntime.NewCreationRegistrar(core, store, store).Register(ctx, st.Work)
	if err == nil || core.commits != 1 {
		t.Fatalf("expected a lost reply after commit: %v", err)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	defer closeStore(t, store)
	memo, known, err := store.CreationMemo(ctx, workID)
	if err != nil || !known || memo.State != ports.CreationOpen || !memo.Direct {
		t.Fatalf("restart lost the open direct creation: %+v, %v, %v", memo, known, err)
	}
	reg := workruntime.NewCreationRegistrar(core, store, store)
	push := workruntime.NewPushEvents(store, store, reg, core).WithCreationReconciliation(store, clock.NewSystem())
	out, err := push.Execute(ctx, workID)
	if err != nil || out.Remote != nil || out.Blocked || core.pushed == 0 || core.commits != 1 {
		t.Fatalf("restart did not reconcile and push: %+v, %v, Core %+v", out, err, core)
	}
	memo, _, err = store.CreationMemo(ctx, workID)
	if err != nil || memo.State != ports.CreationRegistered {
		t.Fatalf("Core confirmation was not persisted: %+v, %v", memo, err)
	}
}

func TestRebindWakesPushOfAnAbandonedSQLiteWork(t *testing.T) {
	ctx := t.Context()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	st := sampleState()
	if _, _, err := store.Apply(ctx, workID, "seed", "seed", fixedTransition(st, sampleEvents(), nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BeginCreation(ctx, workID, 1, st.Work.ConfigRevision, true); err != nil {
		t.Fatal(err)
	}
	if err := store.AbandonCreation(ctx, workID, 1); err != nil {
		t.Fatal(err)
	}
	pushes := store.PushChanges()
	core := &creationCore{id: workID, revision: st.Work.ConfigRevision, commits: 1}
	req := workruntime.RebindRequest{WorkID: workID, CommandID: "rebind"}
	if _, err := workruntime.NewRebind(store, store, core).Execute(ctx, req); err != nil {
		t.Fatal(err)
	}
	select {
	case <-pushes:
	case <-time.After(time.Second):
		t.Fatal("the rebind did not wake the push loop")
	}
	memo, known, err := store.CreationMemo(ctx, workID)
	projection, projectionErr := store.Projection(ctx, workID)
	if err != nil || !known || memo.State != ports.CreationRegistered || projectionErr != nil || projection.State != workstate.ProjectionBaseline {
		t.Fatalf("after rebind: memo %+v, %v, %v, projection %+v, %v", memo, known, err, projection, projectionErr)
	}
}

func TestOutboxAcceptanceSurvivesReopeningBeforeAck(t *testing.T) {
	ctx := t.Context()
	dir := dataDir(t)
	store := openStore(t, dir)
	req := work.Outgoing{Kind: work.OutgoingExecute, WorkID: workID, ExecutionRequestID: "ex-2", ItemID: "i1", Generation: 2, ParticipantID: "p1"}
	if _, _, err := store.Apply(ctx, workID, "seed", "seed", fixedTransition(sampleState(), sampleEvents(), []work.Outgoing{req})); err != nil {
		t.Fatal(err)
	}
	pending, err := store.Pending(ctx, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending: %+v, %v", pending, err)
	}
	id := pending[0].ID
	if err := store.MarkDeliveryAccepted(ctx, id); err != nil {
		t.Fatal(err)
	}
	closeStore(t, store)
	store = openStore(t, dir)
	defer closeStore(t, store)
	acked, accepted, err := store.AckDelivery(ctx, id)
	if err != nil || !acked || !accepted {
		t.Fatalf("first ACK after reopening: %v, %v, %v", acked, accepted, err)
	}
	acked, accepted, err = store.AckDelivery(ctx, id)
	if err != nil || acked || accepted {
		t.Fatalf("repeat ACK after reopening: %v, %v, %v", acked, accepted, err)
	}
}
