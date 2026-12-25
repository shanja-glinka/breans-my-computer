package workruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// holdingExecutor holds the execute requests listed in holds the way the bridge does: with an error that wraps
// ErrNotAccepted and names the status of Core. Every other request is built from the snapshot of its attempt, as the
// bridge builds the body of a submit, and accepted. calls lists the execute requests in the order they were offered.
type holdingExecutor struct {
	*fakeExecutor
	st    *memStore
	holds map[string]string
	sent  map[string]sentBody
	calls []string
}

// Start holds the request while holds names a status for it, and sends it otherwise.
func (h *holdingExecutor) Start(ctx context.Context, req work.Outgoing) (workstate.ExecutionReport, error) {
	h.calls = append(h.calls, req.ExecutionRequestID)
	if status := h.holds[req.ExecutionRequestID]; status != "" {
		return workstate.ExecutionReport{}, fmt.Errorf("submit execution request %q: %w (%s)", req.ExecutionRequestID, workstate.ErrNotAccepted, status)
	}
	st, err := h.st.Load(ctx, req.WorkID)
	if err != nil {
		return workstate.ExecutionReport{}, err
	}
	snap, ok := st.AttemptSnapshot(req.ExecutionRequestID)
	if !ok {
		return workstate.ExecutionReport{}, errors.New("the attempt has no snapshot")
	}
	h.sent[req.ExecutionRequestID] = sentBody{Revision: snap.ConfigRevision, Role: snap.Role, Context: snap.Context, Schema: snap.Schema}
	return h.fakeExecutor.Start(ctx, req)
}

const (
	missingCapability = "waiting_capability capability_missing:workspace.write"
	missingComputer   = "waiting_computer"
)

// heldRig registers the first revision of a role-based work, gives dev and rev one item each, schedules both attempts,
// and returns the rig with an executor that holds the execute request of dev's item with the status.
func heldRig(t *testing.T, status string) (r *rig, ex *holdingExecutor, first, second string) {
	t.Helper()
	r = newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build the feature")
	r.send(t, "c2", "item-2", "rev", "look at the plan")
	r.schedule(t)
	first, second = r.execOf(t, "item-1"), r.execOf(t, "item-2")
	ex = &holdingExecutor{fakeExecutor: r.exec, st: r.st, holds: map[string]string{first: status}, sent: map[string]sentBody{}}
	r.deliver = NewDeliver(r.st, r.box, r.registrar, ex, r.results)
	return r, ex, first, second
}

// registerSecondRevision registers the next revision of the work as the owner does: a new command, a new revision.
func (r *rig) registerSecondRevision(t *testing.T) {
	t.Helper()
	w := roleWork()
	w.ConfigRevision = "asm-2"
	w.Participants = append(w.Participants, work.Participant{ID: "ops", AgentID: "agent-o", Roles: []string{"executor"}, DefaultRole: "executor"})
	res, err := r.reg.Execute(context.Background(), RegisterWorkRequest{CommandID: "register-2", Origin: threadcore.OriginSystem, Work: w, Reconfigure: true})
	if err != nil || !res.Receipt.Applied || res.Receipt.Replayed {
		t.Fatalf("register the second revision: applied=%v replayed=%v err=%v", res.Receipt.Applied, res.Receipt.Replayed, err)
	}
}

// kinds lists the kinds of the pending requests, oldest first.
func (r *rig) kinds(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, p := range r.pending(t) {
		out = append(out, string(p.Outgoing.Kind))
	}
	return out
}

// TestRegisterIsDeliveredBehindAnExecuteHeldForACapability checks the live finding: an execute request that Core holds
// for a missing capability stays first in the outbox, and the register request of the next revision behind it is still
// delivered. The execute request of the other participant of the work, which does not depend on the held attempt, goes
// in the first pass already. The held request is sent again with the snapshot of the first revision once the capability
// comes.
func TestRegisterIsDeliveredBehindAnExecuteHeldForACapability(t *testing.T) {
	r, ex, first, second := heldRig(t, missingCapability)
	ctx := context.Background()
	frozen, _ := r.st.states[testWorkID].AttemptSnapshot(first)

	res, err := r.deliver.Execute(ctx)
	if err != nil || len(res.Failed) != 1 || res.Failed[0].ExecutionRequestID != first || !strings.Contains(res.Failed[0].Err, "capability_missing:workspace.write") {
		t.Fatalf("first pass: failed=%+v err=%v", res.Failed, err)
	}
	if res.Acked != 1 || !slices.Equal(ex.calls, []string{first, second}) {
		t.Fatalf("first pass: acked %d, offered %v, want the other attempt delivered behind the held one", res.Acked, ex.calls)
	}
	if want := []string{string(work.OutgoingExecute)}; !slices.Equal(r.kinds(t), want) {
		t.Fatalf("outbox after the first pass = %v, want the held execute request", r.kinds(t))
	}

	r.registerSecondRevision(t)
	if want := []string{"execute", "register"}; !slices.Equal(r.kinds(t), want) {
		t.Fatalf("outbox = %v, want %v: the register request stands behind the held execute", r.kinds(t), want)
	}
	r.registrar.registered = nil
	ex.calls = nil
	res, err = r.deliver.Execute(ctx)
	if err != nil || len(res.Failed) != 1 || res.Failed[0].ExecutionRequestID != first {
		t.Fatalf("second pass: failed=%+v err=%v, want only the held request", res.Failed, err)
	}
	if !slices.Equal(r.registrar.registered, []string{testWorkID}) || res.Acked != 1 {
		t.Fatalf("second pass: registered %v acked %d, want the register request delivered", r.registrar.registered, res.Acked)
	}
	if !slices.Equal(ex.calls, []string{first}) {
		t.Fatalf("execute requests offered in the second pass = %v, want only the held one, once", ex.calls)
	}
	if want := []string{"execute"}; !slices.Equal(r.kinds(t), want) {
		t.Fatalf("outbox after the second pass = %v", r.kinds(t))
	}
	if r.st.states[testWorkID].Work.ConfigRevision != "asm-2" {
		t.Fatalf("the work holds revision %q, want asm-2", r.st.states[testWorkID].Work.ConfigRevision)
	}

	// The capability comes: the held request goes with the snapshot of the first revision.
	delete(ex.holds, first)
	ex.calls = nil
	if res, err := r.deliver.Execute(ctx); err != nil || len(res.Failed) != 0 || res.Acked != 1 {
		t.Fatalf("third pass: acked=%d failed=%+v err=%v", res.Acked, res.Failed, err)
	}
	if !slices.Equal(ex.calls, []string{first}) {
		t.Fatalf("execute requests offered in the third pass = %v, want %v", ex.calls, []string{first})
	}
	if got := ex.sent[first]; got.Revision != "asm-1" || got.Role != "executor" || got.Context != frozen.Context || !got.Schema {
		t.Fatalf("the held request was sent with %+v, want the frozen snapshot of the first revision", got)
	}
	if got := ex.sent[second]; got.Revision != "asm-1" {
		t.Fatalf("the other request was sent with revision %q, want the one frozen with it", got.Revision)
	}
	if len(r.pending(t)) != 0 {
		t.Fatalf("outbox keeps %v", r.kinds(t))
	}
}

// TestRegisterStaysBehindAnExecuteHeldForTheComputer checks that only a missing capability lets a register request
// pass: an execute request that waits for a computer keeps the register request, and with it the requests behind the
// register request, while the request of another attempt that stands before it goes.
func TestRegisterStaysBehindAnExecuteHeldForTheComputer(t *testing.T) {
	r, ex, first, second := heldRig(t, missingComputer)
	r.registerSecondRevision(t)
	r.send(t, "c3", "item-3", "lead", "look at the obstacle")
	r.schedule(t)
	third := r.execOf(t, "item-3")
	r.registrar.registered = nil
	ex.calls = nil
	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 1 || res.Failed[0].ExecutionRequestID != first || res.Acked != 1 {
		t.Fatalf("pass: acked=%d failed=%+v err=%v, want the held request failed and the one before the register delivered", res.Acked, res.Failed, err)
	}
	if len(r.registrar.registered) != 0 {
		t.Fatalf("the register request overtook the held execute: %v", r.registrar.registered)
	}
	if !slices.Equal(ex.calls, []string{first, second}) || slices.Contains(ex.calls, third) {
		t.Fatalf("execute requests offered = %v, want the held one and the one before the register request, not %s behind it", ex.calls, third)
	}
	if want := []string{"execute", "register", "execute"}; !slices.Equal(r.kinds(t), want) {
		t.Fatalf("outbox = %v, want %v", r.kinds(t), want)
	}
}

// TestTransportFailureHoldsItsChainAndTheRegisterRequest checks that a failure of transport for one execute request holds
// back the chain of its attempt and the register request of the work, which is never overtaken, while the execute request
// of the other attempt, which stands before the register request, is delivered (IMPL-067 F-006).
func TestTransportFailureHoldsItsChainAndTheRegisterRequest(t *testing.T) {
	r, ex, first, second := heldRig(t, "")
	r.exec.failStart[first] = 5
	r.registerSecondRevision(t)
	r.registrar.registered = nil
	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 1 || res.Failed[0].ExecutionRequestID != first || res.Acked != 1 {
		t.Fatalf("pass: acked=%d failed=%+v err=%v", res.Acked, res.Failed, err)
	}
	if !slices.Equal(ex.calls, []string{first, second}) || countOf(r.exec.started, second) != 1 {
		t.Fatalf("execute requests offered = %v, want the failed one and the independent one", ex.calls)
	}
	if len(r.registrar.registered) != 0 {
		t.Fatalf("the register request overtook the failed execute: %v", r.registrar.registered)
	}
	if want := []string{"execute", "register"}; !slices.Equal(r.kinds(t), want) {
		t.Fatalf("outbox = %v, want %v", r.kinds(t), want)
	}
}

// TestAFailingRegisterBehindAHeldExecuteKeepsTheRequestsBehindIt checks that the exception only lets a register request
// be tried: when it fails too, the request of another attempt before it is delivered, the held execute and the register
// stay in the outbox in their order, and the execute request behind the register is not offered. The next pass delivers
// the register request and then the one behind it.
func TestAFailingRegisterBehindAHeldExecuteKeepsTheRequestsBehindIt(t *testing.T) {
	r, ex, first, second := heldRig(t, missingCapability)
	r.registerSecondRevision(t)
	r.send(t, "c3", "item-3", "lead", "look at the obstacle")
	r.schedule(t)
	third := r.execOf(t, "item-3")
	r.registrar.failures = 1
	r.registrar.registered = nil
	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 2 || res.Acked != 1 {
		t.Fatalf("pass: acked=%d failed=%+v err=%v, want the held execute and the register that failed", res.Acked, res.Failed, err)
	}
	if !slices.Equal(ex.calls, []string{first, second}) {
		t.Fatalf("execute requests offered = %v, want the held one and the one before the register: %s waits behind it", ex.calls, third)
	}
	if want := []string{"execute", "register", "execute"}; !slices.Equal(r.kinds(t), want) {
		t.Fatalf("outbox = %v, want the held execute, the register and the execute behind it kept", r.kinds(t))
	}

	ex.calls = nil
	res, err = r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 1 || res.Failed[0].ExecutionRequestID != first || res.Acked != 2 {
		t.Fatalf("next pass: acked=%d failed=%+v err=%v", res.Acked, res.Failed, err)
	}
	if !slices.Equal(ex.calls, []string{first, third}) || !slices.Equal(r.registrar.registered, []string{testWorkID}) {
		t.Fatalf("next pass: offered %v, registered %v, want the register request delivered before %s", ex.calls, r.registrar.registered, third)
	}
}

// foreignExecutor answers every submit with a report that names another execution request.
type foreignExecutor struct {
	*fakeExecutor
	status workstate.ExecutionStatus
	reason string
}

// Start answers without an error and for the wrong request.
func (f *foreignExecutor) Start(_ context.Context, req work.Outgoing) (workstate.ExecutionReport, error) {
	f.started = append(f.started, req.ExecutionRequestID)
	return workstate.ExecutionReport{ExecutionRequestID: "other-request", Status: f.status, Reason: f.reason}, nil
}

// snapshotOf returns the whole stored state of the work as JSON, so a test sees any change of the revision, the journal
// position, the items and the events.
func (r *rig) snapshotOf(t *testing.T) string {
	t.Helper()
	raw, err := json.Marshal(r.st.states[testWorkID])
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestAnswerForAnotherRequestChangesNothing checks that a report that names another execution request is a delivery
// error before anything is recorded: a pending answer with a missing capability writes no hold and does not let a
// register request pass, and an accepted answer does not release a hold that the work already records.
func TestAnswerForAnotherRequestChangesNothing(t *testing.T) {
	ctx := context.Background()
	t.Run("pending with a capability", func(t *testing.T) {
		r, _, first, _ := heldRig(t, "")
		foreign := &foreignExecutor{fakeExecutor: r.exec, status: workstate.ExecutionPending, reason: "capability_missing:workspace.write"}
		notes := NewNotes()
		r.deliver = NewDeliver(r.st, r.box, r.registrar, foreign, r.results).WithNotes(notes)
		r.registerSecondRevision(t)
		r.registrar.registered = nil
		before := r.snapshotOf(t)
		res, err := r.deliver.Execute(ctx)
		// The attempt of the other participant does not depend on the first one, so it is offered too (IMPL-067 F-006),
		// and gets a foreign answer as well.
		if err != nil || len(res.Failed) != 2 || res.Failed[0].ExecutionRequestID != first || !strings.Contains(res.Failed[0].Err, "other-request") || !strings.Contains(res.Failed[1].Err, "other-request") {
			t.Fatalf("pass: failed=%+v err=%v", res.Failed, err)
		}
		if after := r.snapshotOf(t); after != before {
			t.Fatalf("a foreign answer changed the work:\n%s\n%s", before, after)
		}
		if it := r.item(t, "item-1"); it.WaitDetail != "" {
			t.Fatalf("a foreign answer recorded the hold %q", it.WaitDetail)
		}
		if len(r.registrar.registered) != 0 || res.Acked != 0 {
			t.Fatalf("the register request passed a foreign answer: registered %v acked %d", r.registrar.registered, res.Acked)
		}
		if notes.Reason(first) != "" {
			t.Fatalf("a foreign answer left the note %q", notes.Reason(first))
		}
	})
	t.Run("accepted", func(t *testing.T) {
		r, ex, first, _ := heldRig(t, missingCapability)
		notes := NewNotes()
		r.deliver = NewDeliver(r.st, r.box, r.registrar, ex, r.results).WithNotes(notes)
		if res, err := r.deliver.Execute(ctx); err != nil || len(res.Failed) != 1 {
			t.Fatalf("hold pass: %+v %v", res.Failed, err)
		}
		held := r.item(t, "item-1").WaitDetail
		if held != "capability_missing:workspace.write" {
			t.Fatalf("the hold was not recorded: %q", held)
		}
		before := r.snapshotOf(t)
		foreign := &foreignExecutor{fakeExecutor: r.exec, status: workstate.ExecutionRunning}
		r.deliver = NewDeliver(r.st, r.box, r.registrar, foreign, r.results).WithNotes(notes)
		res, err := r.deliver.Execute(ctx)
		if err != nil || len(res.Failed) != 1 || res.Failed[0].ExecutionRequestID != first {
			t.Fatalf("pass: failed=%+v err=%v", res.Failed, err)
		}
		if after := r.snapshotOf(t); after != before || r.item(t, "item-1").WaitDetail != held {
			t.Fatal("a foreign answer released or changed the recorded hold")
		}
		if notes.Reason(first) != held {
			t.Fatalf("a foreign answer changed the note to %q", notes.Reason(first))
		}
	})
}

// TestARunWithoutRolesKeepsItsJournalWhenTheExecutorHolds is the compatibility case: a work without roles, assemblies
// or a folder mode, whose attempt has no schema, gets a pending answer for a missing capability. As before B4 only the
// note changes: the stored state has no hold, no new revision and no new event, a later acceptance writes nothing, and
// a register request still waits behind the execute.
func TestARunWithoutRolesKeepsItsJournalWhenTheExecutorHolds(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	r.schedule(t)
	exec := r.execID(t)
	if snap, _ := r.st.states[testWorkID].AttemptSnapshot(exec); snap.Schema || snap.Role != "" {
		t.Fatalf("the run is not an old one: %+v", snap)
	}
	notes := NewNotes()
	r.deliver = NewDeliver(r.st, r.box, r.registrar, r.exec, r.results).WithNotes(notes)
	r.exec.startStatus, r.exec.reason = workstate.ExecutionPending, "capability_missing:workspace.write"
	before := r.snapshotOf(t)

	w := testWork()
	w.ConfigRevision = "rev-2"
	w.Participants = append(w.Participants, work.Participant{ID: "carol", AgentID: "agent-c"})
	if res, err := r.reg.Execute(context.Background(), RegisterWorkRequest{CommandID: "register-2", Origin: threadcore.OriginSystem, Work: w, Reconfigure: true}); err != nil || !res.Receipt.Applied {
		t.Fatalf("register the second revision: applied=%v err=%v", res.Receipt.Applied, err)
	}
	afterRegister := r.snapshotOf(t)
	r.registrar.registered = nil
	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 1 || res.Failed[0].ExecutionRequestID != exec || res.Acked != 0 {
		t.Fatalf("pass: acked=%d failed=%+v err=%v", res.Acked, res.Failed, err)
	}
	if got := r.snapshotOf(t); got != afterRegister {
		t.Fatalf("the hold of an old run changed the stored work:\n%s\n%s", afterRegister, got)
	}
	if strings.Contains(afterRegister, "attempt_held") || strings.Contains(afterRegister, "capability_missing") || before == "" {
		t.Fatalf("the stored work of an old run names a hold: %s", afterRegister)
	}
	if len(r.registrar.registered) != 0 {
		t.Fatalf("a register request passed the held execute of an old run: %v", r.registrar.registered)
	}
	if notes.Reason(exec) != "capability_missing:workspace.write" {
		t.Fatalf("the note of the old run = %q, want the reason as before", notes.Reason(exec))
	}

	// The executor accepts: the note goes and the stored work still has no hold event.
	r.exec.startStatus = ""
	delete(r.exec.known, exec)
	if res, err := r.deliver.Execute(context.Background()); err != nil || len(res.Failed) != 0 {
		t.Fatalf("accepted pass: %+v %v", res.Failed, err)
	}
	if got := r.snapshotOf(t); got != afterRegister || notes.Reason(exec) != "" {
		t.Fatalf("the acceptance of an old run wrote to the work or kept the note %q", notes.Reason(exec))
	}
}
