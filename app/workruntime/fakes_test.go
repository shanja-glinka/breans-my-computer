package workruntime

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// testWorkID names the work every test registers.
const testWorkID = "work-1"

// memOutbox keeps the outgoing requests in the order they were written and forgets the
// acknowledged ones.
type memOutbox struct {
	next     int64
	pending  []workstate.Pending
	accepted map[int64]bool
}

// add appends the requests of one transaction, each with the next id.
func (o *memOutbox) add(workID string, outs []work.Outgoing) {
	for _, out := range outs {
		o.next++
		o.pending = append(o.pending, workstate.Pending{ID: o.next, WorkID: workID, Outgoing: out})
	}
}

// Pending lists up to limit undelivered requests, oldest first.
func (o *memOutbox) Pending(_ context.Context, limit int) ([]workstate.Pending, error) {
	n := min(limit, len(o.pending))
	return slices.Clone(o.pending[:n]), nil
}

// MarkDeliveryAccepted records the response of Start on its pending request.
func (o *memOutbox) MarkDeliveryAccepted(_ context.Context, id int64) error {
	for _, req := range o.pending {
		if req.ID == id && req.Outgoing.Kind == work.OutgoingExecute {
			if o.accepted == nil {
				o.accepted = make(map[int64]bool)
			}
			o.accepted[id] = true
			return nil
		}
	}
	return fmt.Errorf("unknown execute request %d", id)
}

// AckDelivery forgets one request and reports whether it was pending.
func (o *memOutbox) AckDelivery(_ context.Context, id int64) (acked, accepted bool, err error) {
	before := len(o.pending)
	o.pending = slices.DeleteFunc(o.pending, func(p workstate.Pending) bool { return p.ID == id })
	accepted = o.accepted[id]
	delete(o.accepted, id)
	return before > len(o.pending), accepted, nil
}

// memStore honours the Apply contract: a stored receipt with the same fingerprint is
// replayed without running the transition, another fingerprint is refused, a domain refusal
// is stored and writes nothing else, and an applied transition writes its state, its
// receipt and its outbox requests together. Like the SQLite adapter, a refusal comes back as
// the receipt's refusal code and as an error that matches the domain sentinel.
type memStore struct {
	outbox   *memOutbox
	states   map[string]work.State
	receipts map[string]workstate.Receipt
	applies  int
	runs     int
	// unrouted lists the works Core holds no route of; every other work is routed on epoch 1.
	unrouted map[string]bool
	// bridge holds the Bridge grants saved for each work.
	bridge map[string][]workleasev1.RouteGrant
}

// newMemStore returns an empty store that writes its outbox requests into outbox.
func newMemStore(outbox *memOutbox) *memStore {
	return &memStore{outbox: outbox, states: map[string]work.State{}, receipts: map[string]workstate.Receipt{}}
}

// receiptKey keys a receipt by its work and command.
func receiptKey(workID, commandID string) string {
	return workID + "\x00" + commandID
}

// Apply runs one transition unless the command has a receipt already.
func (m *memStore) Apply(ctx context.Context, workID, commandID, fp string, fn workstate.Transition) (workstate.Receipt, work.State, error) {
	if err := ctx.Err(); err != nil {
		return workstate.Receipt{}, m.states[workID], err
	}
	m.applies++
	key := receiptKey(workID, commandID)
	if rec, ok := m.receipts[key]; ok {
		if rec.Fingerprint != fp {
			return workstate.Receipt{}, m.states[workID], workstate.ErrFingerprintMismatch
		}
		rec.Replayed = true
		return rec, m.states[workID], storedRefusal(rec)
	}
	cur := m.states[workID]
	m.runs++
	next, evs, outs, err := fn(cur)
	if guard, ok := workstate.ResultCommitGuardFrom(ctx); ok {
		unlock := guard.LockCurrent()
		if unlock == nil {
			return workstate.Receipt{}, cur, workstate.ErrSupersededResult
		}
		defer unlock()
	}
	rec := workstate.Receipt{WorkID: workID, CommandID: commandID, Fingerprint: fp}
	if err != nil {
		code, ok := workstate.RefusalCode(err)
		if !ok {
			return workstate.Receipt{}, cur, err
		}
		rec.Refusal = code
		m.receipts[key] = rec
		return rec, cur, storedRefusal(rec)
	}
	rec.Applied = true
	if len(evs) > 0 {
		rec.FirstSeq, rec.LastSeq = evs[0].Seq, evs[len(evs)-1].Seq
	}
	m.states[workID] = next
	m.outbox.add(workID, outs)
	m.receipts[key] = rec
	return rec, next, nil
}

// storedRefusal returns the error that answers a receipt: nil for an applied command, otherwise
// the stored refusal wrapped so that errors.Is matches the domain sentinel.
func storedRefusal(rec workstate.Receipt) error {
	if rec.Applied {
		return nil
	}
	return fmt.Errorf("work command refused: %w", workstate.RefusalError(rec.Refusal))
}

// Load returns the state of a registered work.
func (m *memStore) Load(_ context.Context, workID string) (work.State, error) {
	st, ok := m.states[workID]
	if !ok {
		return work.State{}, workstate.ErrUnknownWork
	}
	return st, nil
}

// WorkRouteEpoch reports route epoch 1 for every work, except the works a test marks unrouted.
func (m *memStore) WorkRouteEpoch(_ context.Context, workID string) (epoch int64, routed bool, err error) {
	if m.unrouted[workID] {
		return 0, false, nil
	}
	return 1, true, nil
}

// BridgeKeys returns the next n Bridge run keys of the work that no attempt carries yet, in counter order.
func (m *memStore) BridgeKeys(_ context.Context, workID string, epoch int64, n int) ([]string, error) {
	used := make(map[string]bool, len(m.states[workID].Attempts))
	for _, a := range m.states[workID].Attempts {
		used[a.ExecutionRequestID] = true
	}
	keys := make([]string, 0, n)
	for counter := int64(1); len(keys) < n; counter++ {
		id, err := workleasev1.ExecutionID(workID, epoch, workleasev1.RouteBridge, counter)
		if err != nil {
			return nil, err
		}
		if !used[id] {
			keys = append(keys, id)
		}
	}
	return keys, nil
}

// SaveBridgeGrant keeps a Bridge grant of its work; a grant of another lane is refused.
func (m *memStore) SaveBridgeGrant(_ context.Context, grant workleasev1.RouteGrant) error {
	if grant.Route != workleasev1.RouteBridge {
		return workleasev1.ErrInvalid
	}
	if m.bridge == nil {
		m.bridge = map[string][]workleasev1.RouteGrant{}
	}
	m.bridge[grant.Scope.WorkID] = append(m.bridge[grant.Scope.WorkID], grant)
	// A stored grant is the route of its work, as the local store makes it.
	delete(m.unrouted, grant.Scope.WorkID)
	return nil
}

// BridgeGrantOf returns the saved Bridge grant of the work whose counter range holds the run key, and false when none does.
func (m *memStore) BridgeGrantOf(_ context.Context, workID, executionID string) (workleasev1.RouteGrant, bool, error) {
	for _, g := range m.bridge[workID] {
		if g.Contains(executionID) {
			return g, true, nil
		}
	}
	return workleasev1.RouteGrant{}, false, nil
}

var _ workstate.BridgeRoutes = (*memStore)(nil)

// fakeExecutor is a deterministic executor. It knows the requests it accepted, answers Start
// idempotently, can fail a Start after it accepted the request (a lost answer), and answers
// Cancel with the statuses queued in cancelNext (and the reasons in cancelReasons), then with cancelled.
type fakeExecutor struct {
	started         []string
	startedOut      []work.Outgoing
	cancelled       []string
	known           map[string]workstate.ExecutionReport
	failStart       map[string]int
	notAccepted     map[string]int
	failStatus      int
	startStatus     workstate.ExecutionStatus
	startResult     string
	reason          string
	cancelNext      []workstate.ExecutionStatus
	cancelReasons   []string
	cancelForeignID string
}

// newFakeExecutor returns an executor that knows no request.
func newFakeExecutor() *fakeExecutor {
	return &fakeExecutor{known: map[string]workstate.ExecutionReport{}, failStart: map[string]int{}, notAccepted: map[string]int{}}
}

// Start accepts the request and reports running, or the start status set by a test.
func (e *fakeExecutor) Start(_ context.Context, req work.Outgoing) (workstate.ExecutionReport, error) {
	id := req.ExecutionRequestID
	e.started = append(e.started, id)
	e.startedOut = append(e.startedOut, req)
	if e.notAccepted[id] > 0 {
		e.notAccepted[id]--
		return workstate.ExecutionReport{}, fmt.Errorf("submit of %q is pending in the executor: %w", id, workstate.ErrNotAccepted)
	}
	if e.failStart[id] > 0 {
		e.failStart[id]--
		return workstate.ExecutionReport{}, errors.New("answer lost after the request was accepted")
	}
	if rep, ok := e.known[id]; ok {
		return rep, nil
	}
	rep := workstate.ExecutionReport{ExecutionRequestID: id, Status: workstate.ExecutionRunning}
	if e.startStatus != "" {
		rep.Status = e.startStatus
		rep.Reason = e.reason
		if e.startStatus == workstate.ExecutionSucceeded {
			rep.Result = e.startResult
		}
	}
	if rep.Status != workstate.ExecutionUnknownRequest {
		e.known[id] = rep
	}
	return rep, nil
}

// Status reports what the executor knows about the request.
func (e *fakeExecutor) Status(_ context.Context, id string) (workstate.ExecutionReport, error) {
	if e.failStatus > 0 {
		e.failStatus--
		return workstate.ExecutionReport{}, errors.New("core unreachable")
	}
	if rep, ok := e.known[id]; ok {
		return rep, nil
	}
	return workstate.ExecutionReport{ExecutionRequestID: id, Status: workstate.ExecutionUnknownRequest}, nil
}

// Cancel records the call and reports the next queued status, cancelled when none is queued.
func (e *fakeExecutor) Cancel(_ context.Context, id string) (workstate.ExecutionReport, error) {
	e.cancelled = append(e.cancelled, id)
	status, reason := workstate.ExecutionCancelled, ""
	if len(e.cancelNext) > 0 {
		status = e.cancelNext[0]
		e.cancelNext = e.cancelNext[1:]
	}
	if len(e.cancelReasons) > 0 {
		reason = e.cancelReasons[0]
		e.cancelReasons = e.cancelReasons[1:]
	}
	rep := workstate.ExecutionReport{ExecutionRequestID: id, Status: status, Reason: reason}
	if status == workstate.ExecutionSucceeded {
		rep.Result = "finished before the cancel"
	}
	e.known[id] = rep
	if e.cancelForeignID != "" {
		rep.ExecutionRequestID = e.cancelForeignID
	}
	return rep, nil
}

// seqIDs generates identifiers in sequence, so tests read the same values on every run.
type seqIDs struct {
	n int
}

// NewID returns the next identifier of the sequence.
func (g *seqIDs) NewID() (string, error) {
	g.n++
	return fmt.Sprintf("id-%03d", g.n), nil
}

// testWork returns a configuration with two participants, one parallel attempt each.
func testWork() work.Work {
	return work.Work{
		ID:               testWorkID,
		OwnerID:          "owner",
		RepresentativeID: "alice",
		Participants:     []work.Participant{{ID: "alice", AgentID: "agent-a"}, {ID: "bob", AgentID: "agent-b"}},
		ConfigRevision:   "rev-1",
		Limits:           work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 3},
	}
}

// acceptInput is the message that opens item-1 for alice.
func acceptInput(messageID string) work.AcceptMessageInput {
	return work.AcceptMessageInput{ItemID: "item-1", MessageID: messageID, AuthorID: "human", Text: "write the summary", AddressedTo: "alice"}
}

// rig wires the scenarios over one store, outbox and executor, as one process does.
// fakeRegistrar confirms the registrations it receives. failures makes the next answers fail, so a test
// can hold a work until its registration is confirmed; refuse makes every answer a final refusal with that code.
type fakeRegistrar struct {
	registered []string
	failures   int
	refuse     string
	elsewhere  bool
}

// Register records the work it was given, fails while failures is positive, or refuses for good when refuse is set or the work is bound to
// another computer.
func (g *fakeRegistrar) Register(_ context.Context, w work.Work) error {
	if g.elsewhere {
		return workstate.ErrBoundElsewhere
	}
	if g.refuse != "" {
		return &workstate.RefusedError{Reason: g.refuse}
	}
	if g.failures > 0 {
		g.failures--
		return errors.New("registration not confirmed")
	}
	g.registered = append(g.registered, w.ID)
	return nil
}

type rig struct {
	box       *memOutbox
	st        *memStore
	registrar *fakeRegistrar
	exec      *fakeExecutor
	ids       *seqIDs
	reg       *RegisterWork
	cmd       *Command
	sched     *Schedule
	results   *RecordResult
	deliver   *Deliver
	recovery  *Recover
}

// newRig returns a rig with an empty store.
func newRig() *rig {
	box := &memOutbox{}
	st := newMemStore(box)
	registrar := &fakeRegistrar{}
	exec := newFakeExecutor()
	ids := &seqIDs{}
	results := NewRecordResult(st)
	deliver := NewDeliver(st, box, registrar, exec, results)
	return &rig{
		box:       box,
		st:        st,
		registrar: registrar,
		exec:      exec,
		ids:       ids,
		reg:       NewRegisterWork(st),
		cmd:       NewCommand(st),
		sched:     NewSchedule(st, ids),
		results:   results,
		deliver:   deliver,
		recovery:  NewRecover(st, exec, deliver, results),
	}
}

// restart builds the delivery and the recovery again over the same durable parts, as a new
// process does after a crash.
func (r *rig) restart() *Recover {
	deliver := NewDeliver(r.st, r.box, r.registrar, r.exec, r.results)
	return NewRecover(r.st, r.exec, deliver, r.results)
}

// register registers testWork, confirms its registration with one delivery pass and fails the test
// when either does not apply. The pass leaves the outbox holding only the requests of the test.
func (r *rig) register(t *testing.T) {
	t.Helper()
	res, err := r.reg.Execute(context.Background(), RegisterWorkRequest{CommandID: "register-1", Origin: threadcore.OriginSystem, Work: testWork()})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if !res.Receipt.Applied {
		t.Fatal("register did not apply")
	}
	r.confirmRegistrations(t)
}

// confirmRegistrations runs one delivery pass that must confirm every register request of the outbox.
func (r *rig) confirmRegistrations(t *testing.T) {
	t.Helper()
	res, err := r.deliver.Execute(context.Background())
	if err != nil || len(res.Failed) != 0 {
		t.Fatalf("confirm registrations: failed %+v, err %v", res.Failed, err)
	}
}

// command sends one command through the Command use case.
func (r *rig) command(t *testing.T, commandID, actor string, origin threadcore.Origin, op any) (CommandResult, error) {
	t.Helper()
	return r.cmd.Execute(context.Background(), CommandRequest{WorkID: testWorkID, CommandID: commandID, Actor: actor, Origin: origin, Op: op})
}

// accept opens item-1 for alice with the message messageID.
func (r *rig) accept(t *testing.T, commandID, messageID string) {
	t.Helper()
	res, err := r.command(t, commandID, "human", threadcore.OriginHuman, acceptInput(messageID))
	if err != nil {
		t.Fatalf("accept %s: %v", messageID, err)
	}
	if !res.Receipt.Applied {
		t.Fatalf("accept %s did not apply", messageID)
	}
}

// schedule runs one Schedule and fails the test on error.
func (r *rig) schedule(t *testing.T) CommandResult {
	t.Helper()
	res, err := r.sched.Execute(context.Background(), ScheduleRequest{WorkID: testWorkID, Origin: threadcore.OriginSystem})
	if err != nil {
		t.Fatalf("schedule: %v", err)
	}
	return res
}

// item returns the item with the id from the stored state.
func (r *rig) item(t *testing.T, id string) work.Item {
	t.Helper()
	it, ok := r.st.states[testWorkID].Item(id)
	if !ok {
		t.Fatalf("item %q is missing", id)
	}
	return it
}

// execID returns the execution request of the newest attempt of the work.
func (r *rig) execID(t *testing.T) string {
	t.Helper()
	attempts := r.st.states[testWorkID].Attempts
	if len(attempts) == 0 {
		t.Fatal("the work has no attempt")
	}
	return attempts[len(attempts)-1].ExecutionRequestID
}

// pending lists the outbox requests that are not acknowledged yet.
func (r *rig) pending(t *testing.T) []workstate.Pending {
	t.Helper()
	pending, err := r.box.Pending(context.Background(), 100)
	if err != nil {
		t.Fatalf("list outbox: %v", err)
	}
	return pending
}
