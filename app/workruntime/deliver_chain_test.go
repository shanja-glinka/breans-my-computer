package workruntime

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// Tests of the order of the delivery of the requests of one work (IMPL-067 F-006): the chain of one attempt keeps its
// order, the register request keeps its place, and a failed request of an attempt (held, not accepted, a cancel not
// confirmed) does not hold the other participants; a failure of the store still holds the whole work.

// executeOrder lists the execution requests of the pending execute requests, in the order of the outbox.
func (r *rig) executeOrder(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, p := range r.pending(t) {
		if p.Outgoing.Kind == work.OutgoingExecute {
			out = append(out, p.Outgoing.ExecutionRequestID)
		}
	}
	return out
}

// TestAHeldAttemptDoesNotHoldACooperatorOfTheSameWork is the finding: dev waits for a capability of the computer, and the
// request of the coordinator of the same work, which has to look into the obstacle, is delivered in the same pass. Neither
// a capability nor a computer that is not there makes the coordinator wait, and each held attempt is offered once a pass.
func TestAHeldAttemptDoesNotHoldACooperatorOfTheSameWork(t *testing.T) {
	for name, status := range map[string]string{"capability": missingCapability, "computer": missingComputer} {
		t.Run(name, func(t *testing.T) {
			r := newRig()
			r.registerRoles(t)
			r.send(t, "c1", "item-1", "dev", "build the feature")
			r.send(t, "c2", "item-2", "lead", "look at the obstacle")
			r.send(t, "c3", "item-3", "rev", "look at the plan")
			r.schedule(t)
			order := r.executeOrder(t)
			if len(order) != 3 {
				t.Fatalf("execute requests = %v, want three", order)
			}
			dev, lead, rev := order[0], order[1], order[2]
			ex := &holdingExecutor{fakeExecutor: r.exec, st: r.st, holds: map[string]string{dev: status}, sent: map[string]sentBody{}}
			r.deliver = NewDeliver(r.st, r.box, r.registrar, ex, r.results)

			res, err := r.deliver.Execute(context.Background())
			if err != nil || len(res.Failed) != 1 || res.Failed[0].ExecutionRequestID != dev || res.Acked != 2 {
				t.Fatalf("pass: acked=%d failed=%+v err=%v, want the coordinator and the reviewer delivered", res.Acked, res.Failed, err)
			}
			if !slices.Equal(ex.calls, []string{dev, lead, rev}) {
				t.Fatalf("execute requests offered = %v, want %v", ex.calls, []string{dev, lead, rev})
			}
			if got := r.kinds(t); len(got) != 1 {
				t.Fatalf("outbox = %v, want the held request only", got)
			}

			// A repeated pass offers the held attempt once and sends nothing twice.
			ex.calls = nil
			res, err = r.deliver.Execute(context.Background())
			if err != nil || len(res.Failed) != 1 || res.Acked != 0 || !slices.Equal(ex.calls, []string{dev}) {
				t.Fatalf("repeated pass: acked=%d failed=%+v offered=%v err=%v", res.Acked, res.Failed, ex.calls, err)
			}
			if countOf(r.exec.started, lead) != 1 || countOf(r.exec.started, rev) != 1 {
				t.Fatalf("the delivered attempts were started again: %v", r.exec.started)
			}
		})
	}
}

// TestTwoHeldAttemptsWaitIndependently checks that every held attempt is offered once a pass, whatever the others do,
// and that the one whose obstacle is gone goes alone.
func TestTwoHeldAttemptsWaitIndependently(t *testing.T) {
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build the feature")
	r.send(t, "c2", "item-2", "lead", "look at the obstacle")
	r.schedule(t)
	order := r.executeOrder(t)
	dev, lead := order[0], order[1]
	ex := &holdingExecutor{fakeExecutor: r.exec, st: r.st, holds: map[string]string{dev: missingCapability, lead: missingComputer}, sent: map[string]sentBody{}}
	r.deliver = NewDeliver(r.st, r.box, r.registrar, ex, r.results)

	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 2 || res.Acked != 0 || !slices.Equal(ex.calls, []string{dev, lead}) {
		t.Fatalf("pass: acked=%d failed=%+v offered=%v err=%v", res.Acked, res.Failed, ex.calls, err)
	}
	delete(ex.holds, lead)
	ex.calls = nil
	res, err = r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 1 || res.Failed[0].ExecutionRequestID != dev || res.Acked != 1 || !slices.Equal(ex.calls, []string{dev, lead}) {
		t.Fatalf("next pass: acked=%d failed=%+v offered=%v err=%v", res.Acked, res.Failed, ex.calls, err)
	}
	delete(ex.holds, dev)
	ex.calls = nil
	if res, err := r.deliver.Execute(context.Background()); err != nil || len(res.Failed) != 0 || res.Acked != 1 || !slices.Equal(ex.calls, []string{dev}) {
		t.Fatalf("last pass: acked=%d failed=%+v offered=%v err=%v", res.Acked, res.Failed, ex.calls, err)
	}
}

// TestACancelStaysBehindTheHeldExecuteOfItsAttempt checks the order of one chain: a cancel of an execution request whose
// execute request is held is not sent, while the cancel of another attempt, which stands behind it, goes.
func TestACancelStaysBehindTheHeldExecuteOfItsAttempt(t *testing.T) {
	r, ex, first, second := heldRig(t, missingCapability)
	r.box.add(testWorkID, []work.Outgoing{
		{Kind: work.OutgoingCancel, WorkID: testWorkID, ExecutionRequestID: first},
		{Kind: work.OutgoingCancel, WorkID: testWorkID, ExecutionRequestID: second},
	})
	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 1 || res.Failed[0].ExecutionRequestID != first {
		t.Fatalf("pass: failed=%+v err=%v", res.Failed, err)
	}
	if !slices.Equal(ex.calls, []string{first, second}) {
		t.Fatalf("execute requests offered = %v", ex.calls)
	}
	if countOf(r.exec.cancelled, first) != 0 {
		t.Fatalf("the cancel of %s overtook its held execute: %v", first, r.exec.cancelled)
	}
	if countOf(r.exec.cancelled, second) != 1 {
		t.Fatalf("the cancel of the other attempt was not sent: %v", r.exec.cancelled)
	}
	kinds := r.kinds(t)
	if want := []string{"execute", "cancel"}; !slices.Equal(kinds, want) {
		t.Fatalf("outbox = %v, want the held execute and its cancel kept in order", kinds)
	}
	for _, p := range r.pending(t) {
		if p.Outgoing.ExecutionRequestID != first {
			t.Fatalf("pending request of %s, want the chain of %s only", p.Outgoing.ExecutionRequestID, first)
		}
	}
}

// TestLimitsExhaustedStillHoldsTheWholeWork checks that the hold of the whole work (K125) is not narrowed to an attempt:
// the answer that the limits of the provider are used up stops the execute requests of every participant of the work for
// the pass, and the work of another id goes on.
func TestLimitsExhaustedStillHoldsTheWholeWork(t *testing.T) {
	clock := &stepClock{now: time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)}
	reset := clock.now.Add(time.Hour)
	r := newRig()
	r.registerCoopWork(t, true)
	r.deliver.WithClock(clock)
	r.send(t, "c1", "item-1", "dev", "build the feature")
	r.send(t, "c2", "item-2", "lead", "look at the obstacle")
	r.schedule(t)
	order := r.executeOrder(t)
	dev, lead := order[0], order[1]
	ex := &holdingExecutor{fakeExecutor: r.exec, st: r.st, holds: map[string]string{dev: "limits_exhausted:" + reset.Format(time.RFC3339)}, sent: map[string]sentBody{}}
	r.deliver = NewDeliver(r.st, r.box, r.registrar, ex, r.results).WithClock(clock)

	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 1 || res.Failed[0].ExecutionRequestID != dev || res.Acked != 0 {
		t.Fatalf("pass: acked=%d failed=%+v err=%v", res.Acked, res.Failed, err)
	}
	if !slices.Equal(ex.calls, []string{dev}) {
		t.Fatalf("execute requests offered = %v, want %s only: the limits hold the whole work", ex.calls, dev)
	}
	if st := r.st.states[testWorkID]; st.Hold == nil || st.Hold.UntilMs != reset.UnixMilli() {
		t.Fatalf("hold = %+v, want until %d", st.Hold, reset.UnixMilli())
	}
	if got := r.kinds(t); !slices.Equal(got, []string{"execute", "execute"}) || countOf(r.exec.started, lead) != 0 {
		t.Fatalf("outbox = %v, started %v, want both requests kept and %s not started", got, r.exec.started, lead)
	}
}

// TestAHeldAttemptOfOneWorkDoesNotTouchAnotherWork checks that the chains are keyed by work too.
func TestAHeldAttemptOfOneWorkDoesNotTouchAnotherWork(t *testing.T) {
	r := newRig()
	r.register(t)
	r.registerWork(t, "work-2")
	r.acceptIn(t, testWorkID, "accept-1", "msg-1")
	r.acceptIn(t, "work-2", "accept-2", "msg-2")
	w1, w2 := r.scheduleIn(t, testWorkID), r.scheduleIn(t, "work-2")
	r.exec.notAccepted[w1] = 1
	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 1 || res.Failed[0].ExecutionRequestID != w1 || res.Acked != 1 {
		t.Fatalf("pass: acked=%d failed=%+v err=%v", res.Acked, res.Failed, err)
	}
	if countOf(r.exec.started, w2) != 1 {
		t.Fatalf("the request of the other work was not started: %v", r.exec.started)
	}
}

// TestARunWithoutRolesHoldsOnlyTheChainOfItsAttempt is the compatibility case: an attempt that records no hold (no role,
// no action schema) only gets a note when the executor holds it, and the attempt of the other participant of the work is
// delivered in the same pass (IMPL-067 F-006); TestARunWithoutRolesKeepsItsJournalWhenTheExecutorHolds checks that the
// register request still waits behind it.
func TestARunWithoutRolesHoldsOnlyTheChainOfItsAttempt(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	if res, err := r.cmd.Execute(context.Background(), CommandRequest{WorkID: testWorkID, CommandID: "accept-2", Actor: "human", Origin: threadcore.OriginHuman, Op: work.AcceptMessageInput{ItemID: "item-2", MessageID: "msg-2", AuthorID: "human", Text: "write the notes", AddressedTo: "bob"}}); err != nil || !res.Receipt.Applied {
		t.Fatalf("accept for bob: applied=%v err=%v", res.Receipt.Applied, err)
	}
	r.schedule(t)
	attempts := r.st.states[testWorkID].Attempts
	if len(attempts) != 2 {
		t.Fatalf("attempts = %d, want one for alice and one for bob", len(attempts))
	}
	first, second := attempts[0].ExecutionRequestID, attempts[1].ExecutionRequestID
	r.exec.notAccepted[first] = 1
	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 1 || res.Failed[0].ExecutionRequestID != first || res.Acked != 1 {
		t.Fatalf("pass: acked=%d failed=%+v err=%v", res.Acked, res.Failed, err)
	}
	if countOf(r.exec.started, second) != 1 {
		t.Fatalf("the independent attempt of an old run was not started: %v", r.exec.started)
	}
	res, err = r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 0 || res.Acked != 1 || countOf(r.exec.started, second) != 1 || countOf(r.exec.started, first) != 2 {
		t.Fatalf("next pass: acked=%d failed=%+v started=%v err=%v", res.Acked, res.Failed, r.exec.started, err)
	}
}

// stopRunning delivers the execute request of a scheduled attempt and stops its item, which queues a cancel of it.
func (r *rig) stopRunning(t *testing.T, itemID string) string {
	t.Helper()
	exec := r.execOf(t, itemID)
	if res, err := r.deliver.Execute(context.Background()); err != nil || len(res.Failed) != 0 || countOf(r.exec.started, exec) != 1 {
		t.Fatalf("deliver %s: failed=%+v err=%v", exec, res.Failed, err)
	}
	if _, err := r.command(t, "stop-"+itemID, "owner", threadcore.OriginHuman, work.StopInput{ItemID: itemID, ActorID: "owner"}); err != nil {
		t.Fatalf("stop %s: %v", itemID, err)
	}
	if got := r.kinds(t); !slices.Equal(got, []string{"cancel"}) {
		t.Fatalf("outbox after the stop = %v, want the cancel", got)
	}
	return exec
}

// TestAPendingCancelDoesNotHoldAnotherAttemptOfTheWork is the second half of the finding: the executor has not confirmed
// the cancel of one attempt, and the execute request of another participant of the same work, behind it in the outbox,
// is delivered in the same pass. The next pass sends the cancel again and nothing else: the delivered request is not
// started twice.
func TestAPendingCancelDoesNotHoldAnotherAttemptOfTheWork(t *testing.T) {
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build the feature")
	r.schedule(t)
	dev := r.stopRunning(t, "item-1")
	r.send(t, "c2", "item-2", "rev", "look at the plan")
	r.schedule(t)
	rev := r.execOf(t, "item-2")
	if got := r.kinds(t); !slices.Equal(got, []string{"cancel", "execute"}) {
		t.Fatalf("outbox = %v, want the cancel of dev before the execute of rev", got)
	}
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionPending}

	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 1 || res.Failed[0].ExecutionRequestID != dev || res.Acked != 1 {
		t.Fatalf("pass: acked=%d failed=%+v err=%v, want the cancel failed and rev delivered", res.Acked, res.Failed, err)
	}
	if countOf(r.exec.started, rev) != 1 || countOf(r.exec.cancelled, dev) != 1 {
		t.Fatalf("started %v, cancelled %v, want rev started and the cancel of dev sent once", r.exec.started, r.exec.cancelled)
	}
	if got := r.kinds(t); !slices.Equal(got, []string{"cancel"}) {
		t.Fatalf("outbox = %v, want the pending cancel only", got)
	}

	res, err = r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 0 || res.Acked != 1 {
		t.Fatalf("next pass: acked=%d failed=%+v err=%v", res.Acked, res.Failed, err)
	}
	if countOf(r.exec.cancelled, dev) != 2 || countOf(r.exec.started, rev) != 1 || len(r.pending(t)) != 0 {
		t.Fatalf("next pass: cancelled %v, started %v, pending %d, want the cancel sent again and rev not again", r.exec.cancelled, r.exec.started, len(r.pending(t)))
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopped {
		t.Fatalf("item-1 after the confirmed cancel: %s, want stopped", it.State)
	}
}

// TestAPendingCancelKeepsTheRegisterRequest checks that the register request is never overtaken: behind a cancel the
// executor has not confirmed, the register request and the execute request behind it wait, and the next pass delivers
// them in their order.
func TestAPendingCancelKeepsTheRegisterRequest(t *testing.T) {
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build the feature")
	r.schedule(t)
	dev := r.stopRunning(t, "item-1")
	r.registerSecondRevision(t)
	r.send(t, "c2", "item-2", "rev", "look at the plan")
	r.schedule(t)
	rev := r.execOf(t, "item-2")
	if got := r.kinds(t); !slices.Equal(got, []string{"cancel", "register", "execute"}) {
		t.Fatalf("outbox = %v", got)
	}
	r.registrar.registered = nil
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionPending}

	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 1 || res.Failed[0].ExecutionRequestID != dev || res.Acked != 0 {
		t.Fatalf("pass: acked=%d failed=%+v err=%v", res.Acked, res.Failed, err)
	}
	if len(r.registrar.registered) != 0 || countOf(r.exec.started, rev) != 0 {
		t.Fatalf("a request overtook the register request: registered %v, started %v", r.registrar.registered, r.exec.started)
	}

	res, err = r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 0 || res.Acked != 3 {
		t.Fatalf("next pass: acked=%d failed=%+v err=%v", res.Acked, res.Failed, err)
	}
	if !slices.Equal(r.registrar.registered, []string{testWorkID}) || countOf(r.exec.started, rev) != 1 {
		t.Fatalf("next pass: registered %v, started %v", r.registrar.registered, r.exec.started)
	}
}

// TestAPendingStopProbeHoldsOnlyItsAttempt checks the probe of a stopping attempt whose execute was never sent: the
// executor has not confirmed it, so the probe and the cancel behind it wait, and the attempt of the other participant is
// delivered. The next pass confirms the stop and sends the cancel behind it.
func TestAPendingStopProbeHoldsOnlyItsAttempt(t *testing.T) {
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build the feature")
	r.send(t, "c2", "item-2", "rev", "look at the plan")
	r.schedule(t)
	dev, rev := r.execOf(t, "item-1"), r.execOf(t, "item-2")
	if _, err := r.command(t, "stop-1", "owner", threadcore.OriginHuman, work.StopInput{ItemID: "item-1", ActorID: "owner"}); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if got := r.kinds(t); !slices.Equal(got, []string{"execute", "execute", "cancel"}) {
		t.Fatalf("outbox = %v", got)
	}
	r.exec.cancelNext = []workstate.ExecutionStatus{workstate.ExecutionPending}

	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 1 || res.Failed[0].ExecutionRequestID != dev || res.Acked != 1 {
		t.Fatalf("pass: acked=%d failed=%+v err=%v", res.Acked, res.Failed, err)
	}
	if countOf(r.exec.started, dev) != 0 || countOf(r.exec.started, rev) != 1 || countOf(r.exec.cancelled, dev) != 1 {
		t.Fatalf("started %v, cancelled %v, want rev started and one probe of dev", r.exec.started, r.exec.cancelled)
	}

	res, err = r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 0 || res.Acked != 2 || countOf(r.exec.started, rev) != 1 || countOf(r.exec.started, dev) != 0 {
		t.Fatalf("next pass: acked=%d failed=%+v started=%v err=%v", res.Acked, res.Failed, r.exec.started, err)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemStopped {
		t.Fatalf("item-1 after the confirmed probe: %s, want stopped", it.State)
	}
}

// failingStore fails the next loads of the work, as a store whose read breaks.
type failingStore struct {
	*memStore
	failLoads int
}

// Load fails while failLoads is positive and reads the store otherwise.
func (s *failingStore) Load(ctx context.Context, workID string) (work.State, error) {
	if s.failLoads > 0 {
		s.failLoads--
		return work.State{}, errors.New("database is locked")
	}
	return s.memStore.Load(ctx, workID)
}

// TestAStoreFailureHoldsTheWholeWork checks that a failure of the store is not narrowed to a chain: the work cannot be
// read, so no request of it is offered for the rest of the pass, and the next pass delivers both attempts once.
func TestAStoreFailureHoldsTheWholeWork(t *testing.T) {
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build the feature")
	r.send(t, "c2", "item-2", "rev", "look at the plan")
	r.schedule(t)
	dev, rev := r.execOf(t, "item-1"), r.execOf(t, "item-2")
	st := &failingStore{memStore: r.st, failLoads: 1}
	r.deliver = NewDeliver(st, r.box, r.registrar, r.exec, r.results)

	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 1 || res.Failed[0].ExecutionRequestID != dev || res.Acked != 0 {
		t.Fatalf("pass: acked=%d failed=%+v err=%v", res.Acked, res.Failed, err)
	}
	if len(r.exec.started) != 0 {
		t.Fatalf("a request of a work the store cannot read was started: %v", r.exec.started)
	}
	res, err = r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 0 || res.Acked != 2 || !slices.Equal(r.exec.started, []string{dev, rev}) {
		t.Fatalf("next pass: acked=%d failed=%+v started=%v err=%v", res.Acked, res.Failed, r.exec.started, err)
	}
}
