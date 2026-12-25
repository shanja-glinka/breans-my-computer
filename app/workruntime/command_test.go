package workruntime

import (
	"context"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestCommandReplayReturnsReceiptWithoutSecondTransition checks that a repeated command returns
// its receipt and runs no transition, and that the same id with another payload is refused.
func TestCommandReplayReturnsReceiptWithoutSecondTransition(t *testing.T) {
	r := newRig()
	r.register(t)
	first, err := r.command(t, "accept-1", "human", threadcore.OriginHuman, acceptInput("msg-1"))
	if err != nil {
		t.Fatalf("first delivery: %v", err)
	}
	runs := r.st.runs
	second, err := r.command(t, "accept-1", "human", threadcore.OriginHuman, acceptInput("msg-1"))
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !second.Receipt.Replayed {
		t.Fatal("the repeated command was not a replay")
	}
	if r.st.runs != runs {
		t.Fatalf("the repeated command ran the transition again: %d runs, want %d", r.st.runs, runs)
	}
	if second.Receipt.FirstSeq != first.Receipt.FirstSeq || second.Receipt.LastSeq != first.Receipt.LastSeq {
		t.Fatal("the replay returned other journal positions")
	}
	if _, err := r.command(t, "accept-1", "human", threadcore.OriginHuman, acceptInput("msg-2")); !errors.Is(err, workstate.ErrFingerprintMismatch) {
		t.Fatalf("a reused command id with another payload: got %v, want a fingerprint mismatch", err)
	}
}

// TestConcurrentAssignWithSameRevisionOneWins is the A12 case: two assignments made against the same
// revision, where the first one applies and the second gets the stale revision and the current item.
func TestConcurrentAssignWithSameRevisionOneWins(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	revision := r.item(t, "item-1").Revision

	win, err := r.command(t, "assign-bob", "owner", threadcore.OriginHuman, work.AssignInput{ItemID: "item-1", AssigneeID: "bob", ExpectedRevision: revision})
	if err != nil || !win.Receipt.Applied {
		t.Fatalf("the first assignment: applied=%v err=%v", win.Receipt.Applied, err)
	}
	late, err := r.command(t, "assign-alice", "owner", threadcore.OriginHuman, work.AssignInput{ItemID: "item-1", AssigneeID: "alice", ExpectedRevision: revision})
	if !errors.Is(err, work.ErrStaleRevision) {
		t.Fatalf("the second assignment: got %v, want a stale revision", err)
	}
	var stale work.StaleRevisionError
	if !errors.As(err, &stale) {
		t.Fatalf("the stale refusal does not carry the current item: %v", err)
	}
	if stale.Current.AssigneeID != "bob" || stale.Current.Revision != revision+1 {
		t.Fatalf("the current item is %q at revision %d, want bob at %d", stale.Current.AssigneeID, stale.Current.Revision, revision+1)
	}
	if late.Receipt.Refusal != "stale_revision" {
		t.Fatalf("the receipt refusal is %q, want stale_revision", late.Receipt.Refusal)
	}
	if got, ok := late.State.Item("item-1"); !ok || got.Revision != revision+1 {
		t.Fatal("the result state does not hold the current item")
	}
}

// TestCommandRefusesOperationNamingAnotherActorBeforeTheStore checks that an operation naming another
// actor is refused with work.ErrForbidden and never reaches the store.
func TestCommandRefusesOperationNamingAnotherActorBeforeTheStore(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	applies := r.st.applies
	_, err := r.command(t, "stop-1", "alice", threadcore.OriginHuman, work.StopInput{ItemID: "item-1", ActorID: "owner"})
	if !errors.Is(err, work.ErrForbidden) {
		t.Fatalf("a stop naming another actor: got %v, want forbidden", err)
	}
	if r.st.applies != applies {
		t.Fatal("the refused command reached the store")
	}
}

// TestCommandRejectsUnsupportedOperation checks that an input the command entry does not apply is
// refused before the store.
func TestCommandRejectsUnsupportedOperation(t *testing.T) {
	r := newRig()
	r.register(t)
	applies := r.st.applies
	_, err := r.command(t, "reg-2", "owner", threadcore.OriginSystem, work.RegisterWorkInput{})
	if !errors.Is(err, ErrUnsupportedOp) {
		t.Fatalf("got %v, want an unsupported operation", err)
	}
	if r.st.applies != applies {
		t.Fatal("an unsupported operation reached the store")
	}
}

// receiptOnlyStore reports a refusal only in the receipt with a nil error, which is how the port
// text reads, while memStore and the SQLite adapter also return the error.
type receiptOnlyStore struct {
	workstate.Store
}

// Apply forwards to the wrapped store and drops the refusal error, keeping the receipt.
func (s receiptOnlyStore) Apply(ctx context.Context, workID, commandID, fp string, fn workstate.Transition) (workstate.Receipt, work.State, error) {
	rec, st, err := s.Store.Apply(ctx, workID, commandID, fp, fn)
	if err != nil && work.IsRefusal(err) {
		return rec, st, nil
	}
	return rec, st, err
}

// TestRefusalInReceiptOnlyStillMapsToDomainError checks that a stale revision reported only in the receipt
// still comes back as work.StaleRevisionError with the current item.
func TestRefusalInReceiptOnlyStillMapsToDomainError(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	revision := r.item(t, "item-1").Revision
	uc := NewCommand(receiptOnlyStore{Store: r.st})

	res, err := uc.Execute(context.Background(), CommandRequest{WorkID: testWorkID, CommandID: "assign-stale", Actor: "owner", Origin: threadcore.OriginHuman, Op: work.AssignInput{ItemID: "item-1", AssigneeID: "bob", ExpectedRevision: revision - 1}})
	var stale work.StaleRevisionError
	if !errors.As(err, &stale) {
		t.Fatalf("a refusal reported only in the receipt: got %v, want the stale revision with its item", err)
	}
	if stale.Current.Revision != revision || res.Receipt.Refusal != "stale_revision" {
		t.Fatalf("current revision %d and refusal %q, want %d and stale_revision", stale.Current.Revision, res.Receipt.Refusal, revision)
	}
}

// commandEntry is the single entry of the work operations that every transport calls.
type commandEntry interface {
	Execute(ctx context.Context, req CommandRequest) (CommandResult, error)
}

// cliAccept stands for the CLI transport: it builds its request and calls the entry.
func cliAccept(ctx context.Context, entry commandEntry) (CommandResult, error) {
	return entry.Execute(ctx, CommandRequest{WorkID: testWorkID, CommandID: "cli-accept", Actor: "human", Origin: threadcore.OriginHuman, Op: acceptInput("msg-1")})
}

// mcpAssign stands for the MCP transport: it builds its request and calls the same entry.
func mcpAssign(ctx context.Context, entry commandEntry, revision int64) (CommandResult, error) {
	return entry.Execute(ctx, CommandRequest{WorkID: testWorkID, CommandID: "mcp-assign", Actor: "owner", Origin: threadcore.OriginAgent, Op: work.AssignInput{ItemID: "item-1", AssigneeID: "bob", ExpectedRevision: revision}})
}

// TestCommandIsTheOneEntryForCLIAndMCP checks that the CLI and the MCP caller share one Command instance
// and one store, so both writes land in the same journal.
func TestCommandIsTheOneEntryForCLIAndMCP(t *testing.T) {
	r := newRig()
	r.register(t)
	entry := commandEntry(r.cmd)
	ctx := context.Background()
	cli, err := cliAccept(ctx, entry)
	if err != nil {
		t.Fatalf("the CLI accept: %v", err)
	}
	revision := r.item(t, "item-1").Revision
	res, err := mcpAssign(ctx, entry, revision)
	if err != nil || !res.Receipt.Applied {
		t.Fatalf("the MCP assign: applied=%v err=%v", res.Receipt.Applied, err)
	}
	if r.st.runs != 3 {
		t.Fatalf("transitions run: %d, want 3 (register, accept, assign)", r.st.runs)
	}
	if got := r.item(t, "item-1").AssigneeID; got != "bob" {
		t.Fatalf("the item is assigned to %q, want bob", got)
	}
	if res.Receipt.FirstSeq <= cli.Receipt.LastSeq {
		t.Fatalf("the MCP write journal position %d does not follow the CLI write at %d", res.Receipt.FirstSeq, cli.Receipt.LastSeq)
	}
}

// TestAssignFingerprintStaysAsBeforeTheActor is the compatibility of the receipts: an assignment stored before the
// actor existed has the fingerprint of its payload without it, and the same command after the update has the same one,
// so a repeat replays the receipt. The actor of a person is not part of the fingerprint; a service actor is.
func TestAssignFingerprintStaysAsBeforeTheActor(t *testing.T) {
	type oldAssign struct {
		CommandRef       string
		Origin           threadcore.Origin
		ItemID           string
		AssigneeID       string
		ExpectedRevision int64
		Role             string `json:",omitempty"`
	}
	old := mustFingerprint(t, "Assign", oldAssign{CommandRef: "c", Origin: threadcore.OriginHuman, ItemID: "item-1", AssigneeID: "bob", ExpectedRevision: 2})
	op := work.AssignInput{ItemID: "item-1", AssigneeID: "bob", ExpectedRevision: 2}
	p, err := prepareOpFor(op, "c", "owner", threadcore.OriginHuman, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if p.fingerprint != old {
		t.Fatal("the fingerprint of an assignment changed with the actor")
	}
	other, err := prepareOpFor(op, "c", "other", threadcore.OriginHuman, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if other.fingerprint == old {
		t.Fatal("an assignment of another actor has the fingerprint of the owner")
	}
	svc, err := prepareOpFor(op, "c", work.CooperatorID, threadcore.OriginAgent, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if svc.fingerprint == old {
		t.Fatal("an assignment of the cooperator has the fingerprint of an owner assignment")
	}
}

// TestAssignReplaysItsReceiptAfterTheUpdate repeats an applied assignment under its command id.
func TestAssignReplaysItsReceiptAfterTheUpdate(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	revision := r.item(t, "item-1").Revision
	op := work.AssignInput{ItemID: "item-1", AssigneeID: "bob", ExpectedRevision: revision}
	first, err := r.command(t, "assign-bob", "owner", threadcore.OriginHuman, op)
	if err != nil || !first.Receipt.Applied {
		t.Fatalf("first assignment: applied=%v err=%v", first.Receipt.Applied, err)
	}
	again, err := r.command(t, "assign-bob", "owner", threadcore.OriginHuman, op)
	if err != nil || !again.Receipt.Replayed {
		t.Fatalf("the repeat: replayed=%v err=%v", again.Receipt.Replayed, err)
	}
}

// TestAssignReplayIsRefusedForAnotherActor is F9: the receipt of an owner assignment is not handed to another actor
// that repeats the command id and the payload.
func TestAssignReplayIsRefusedForAnotherActor(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	revision := r.item(t, "item-1").Revision
	op := work.AssignInput{ItemID: "item-1", AssigneeID: "bob", ExpectedRevision: revision}
	if res, err := r.command(t, "assign-bob", "owner", threadcore.OriginHuman, op); err != nil || !res.Receipt.Applied {
		t.Fatalf("owner assignment: applied=%v err=%v", res.Receipt.Applied, err)
	}
	res, err := r.command(t, "assign-bob", "other", threadcore.OriginHuman, op)
	if err == nil || res.Receipt.Applied {
		t.Fatalf("another actor got a receipt: applied=%v err=%v", res.Receipt.Applied, err)
	}
	if !errors.Is(err, workstate.ErrFingerprintMismatch) {
		t.Fatalf("another actor repeating the command: %v, want a fingerprint mismatch", err)
	}
	// The owner's own replay still works.
	again, err := r.command(t, "assign-bob", "owner", threadcore.OriginHuman, op)
	if err != nil || !again.Receipt.Replayed {
		t.Fatalf("the owner's replay: replayed=%v err=%v", again.Receipt.Replayed, err)
	}
}

// TestServiceActorNeverComesInFromOutside is F10: a command that enters through Execute, whatever its origin, cannot
// name a service participant as its actor; the cooperator acts through the trusted preparation of its own turn.
func TestServiceActorNeverComesInFromOutside(t *testing.T) {
	r := newRig()
	r.register(t)
	r.accept(t, "accept-1", "msg-1")
	runs := r.st.runs
	op := work.AssignInput{ItemID: "item-1", AssigneeID: "bob", ExpectedRevision: r.item(t, "item-1").Revision}
	for _, origin := range []threadcore.Origin{threadcore.OriginHuman, threadcore.OriginAgent} {
		for _, actor := range []string{work.CooperatorID, work.AmbientID} {
			_, err := r.command(t, "assign-svc", actor, origin, op)
			if !errors.Is(err, work.ErrForbidden) {
				t.Fatalf("external %s as %s: %v, want forbidden", origin, actor, err)
			}
		}
	}
	if r.st.runs != runs {
		t.Fatal("a refused service actor reached the store")
	}

	// The action of the cooperator in its own turn: the trusted preparation takes the actor, and the domain lets it
	// reassign a part below its own item.
	s, _, _, err := work.State{}.RegisterWork(work.RegisterWorkInput{CommandRef: "reg", Origin: threadcore.OriginSystem, Work: work.Work{
		ID: "w", OwnerID: "owner", RepresentativeID: "alice", ConfigRevision: "r1",
		Participants: []work.Participant{
			{ID: "alice", AgentID: "agent-a"},
			{ID: "bob", AgentID: "agent-b"},
			{ID: "carol", AgentID: "agent-c"},
			{ID: work.CooperatorID, AgentID: "system:cooperator", Kind: work.ParticipantCooperator},
		},
		Limits: work.Limits{MaxParallelPerParticipant: 4, MaxAttempts: 2},
	}})
	if err != nil {
		t.Fatal(err)
	}
	step := func(next work.State, _ []work.Event, _ []work.Outgoing, err error) work.State {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	s = step(s.AcceptMessage(work.AcceptMessageInput{CommandRef: "m", Origin: threadcore.OriginHuman, ItemID: "x", MessageID: "mx", AuthorID: "owner", Text: "t"}))
	s = step(s.Schedule(work.ScheduleInput{CommandRef: "s1", Origin: threadcore.OriginSystem, ParticipantID: "alice", Attempts: []work.AttemptSlot{{AttemptID: "a1", ExecutionRequestID: "e1"}}}))
	s = step(s.Delegate(work.DelegateInput{CommandRef: "d1", Origin: threadcore.OriginAgent, ExecutionRequestID: "e1", ChildItemID: "c1", TargetID: work.CooperatorID, Goal: "organise"}))
	s = step(s.Schedule(work.ScheduleInput{CommandRef: "s2", Origin: threadcore.OriginSystem, ParticipantID: work.CooperatorID, NowMs: 1_000, Attempts: []work.AttemptSlot{{AttemptID: "a2", ExecutionRequestID: "e2"}}}))
	s = step(s.Delegate(work.DelegateInput{CommandRef: "d2", Origin: threadcore.OriginAgent, ExecutionRequestID: "e2", ChildItemID: "g1", TargetID: "bob", Goal: "part"}))
	g1, _ := s.Item("g1")
	p, err := prepareOpFor(work.AssignInput{ItemID: "g1", AssigneeID: "carol", ExpectedRevision: g1.Revision}, "assign-g1", work.CooperatorID, threadcore.OriginAgent, "owner")
	if err != nil {
		t.Fatal(err)
	}
	next, _, _, err := p.transition(s)
	if err != nil {
		t.Fatalf("the cooperator reassigning its part from its turn: %v", err)
	}
	if got, _ := next.Item("g1"); got.AssigneeID != "carol" {
		t.Fatalf("g1 = %+v, want carol", got)
	}
}
