package workruntime

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// assistantFakeJournal is the intake journal of these tests. It counts what the intake commits and answers as the store does.
type assistantFakeJournal struct {
	gaps, commands int
	err            error
	// refusal, when set, is the domain refusal the journal records for the command.
	refusal string
}

func (j *assistantFakeJournal) ApplyWorkInput(_ context.Context, input workbridgev1.WorkInput) (workbridgev1.WorkInputAck, error) {
	j.gaps++
	return assistantAckOf(input), j.err
}

func (j *assistantFakeJournal) ApplyAssistantCommand(_ context.Context, input workbridgev1.WorkInput, _ string, _ workstate.Transition) (workbridgev1.WorkInputAck, workstate.Receipt, error) {
	j.commands++
	if j.err != nil {
		return workbridgev1.WorkInputAck{}, workstate.Receipt{}, j.err
	}
	if j.refusal != "" {
		return assistantAckOf(input), workstate.Receipt{Refusal: j.refusal}, nil
	}
	return assistantAckOf(input), workstate.Receipt{Applied: true}, nil
}

// assistantAckOf confirms the exact input at its position.
func assistantAckOf(input workbridgev1.WorkInput) workbridgev1.WorkInputAck {
	return workbridgev1.WorkInputAck{Header: wire.V1(), Scope: input.Scope, InputID: input.Origin.InputID, WorkSeq: input.Origin.WorkSeq, Digest: input.Digest}
}

// assistantFakeRoute records the owner messages it is given and answers with err.
type assistantFakeRoute struct {
	inputs []workbridgev1.WorkInput
	err    error
}

func (r *assistantFakeRoute) RouteOwnerInput(_ context.Context, input workbridgev1.WorkInput, _ workstate.SiteCommand) error {
	r.inputs = append(r.inputs, input)
	return r.err
}

func (r *assistantFakeRoute) EnsureScope(context.Context, workleasev1.WorkScope) error { return r.err }

// assistantTestClock is a fixed clock for the intake.
type assistantTestClock struct{}

func (assistantTestClock) Now() time.Time { return time.UnixMilli(1_800_000_000_000).UTC() }

// assistantOwnerCommand returns a leased owner message of the test work with the typed input it arrived with.
func assistantOwnerCommand(t *testing.T, id string, seq int64) workstate.SiteCommand {
	t.Helper()
	args := json.RawMessage(`{"text":"write the summary"}`)
	workID := testWork().ID
	dispatch, err := workbridgev1.Command{CommandID: id, WorkID: workID, Op: workbridgev1.OpAcceptMessage, Args: args}.DispatchDigest()
	if err != nil {
		t.Fatal(err)
	}
	input := workbridgev1.WorkInput{
		Header: wire.V1(),
		Scope:  workleasev1.WorkScope{OwnerID: "owner", WorkID: workID, ContainerID: "container", ConversationID: "conversation", BindingEpoch: 1, RouteEpoch: 1},
		Origin: workleasev1.InputOrigin{
			InputID: "input-" + id, SourceKind: workleasev1.OwnerMessage, SourceMessageID: "source-" + id,
			OriginalAuthor: "owner", OwnerID: "owner", WorkSeq: seq, RightGeneration: 1,
		},
		CommandID: id, WorkContractVersion: workbridgev1.WorkCommandVersion, DispatchDigest: dispatch,
	}
	if input.Digest, err = input.InputDigest(); err != nil {
		t.Fatal(err)
	}
	return workstate.SiteCommand{CommandID: id, WorkID: workID, Op: workbridgev1.OpAcceptMessage, Args: args, DeliveryCount: 1, WorkInput: &input}
}

// assistantGapCommand returns a leased gap tombstone of the test work for the input at seq.
func assistantGapCommand(t *testing.T, id string, seq int64) workstate.SiteCommand {
	t.Helper()
	workID := testWork().ID
	input := workbridgev1.WorkInput{
		Header: wire.V1(),
		Scope:  workleasev1.WorkScope{OwnerID: "owner", WorkID: workID, ContainerID: "container", ConversationID: "conversation", BindingEpoch: 1, RouteEpoch: 1},
		Origin: workleasev1.InputOrigin{
			InputID: "input-gap", SourceKind: workleasev1.OwnerMessage, SourceMessageID: "source-gap",
			OriginalAuthor: "owner", OwnerID: "owner", WorkSeq: seq, RightGeneration: 1,
		},
		Gap: &workbridgev1.InputGap{Reason: workbridgev1.GapRevoked, OperationID: "revoke-1", ProofDigest: workleasev1.Digest([]byte("revoke-1"))},
	}
	var err error
	if input.Digest, err = input.InputDigest(); err != nil {
		t.Fatal(err)
	}
	return workstate.SiteCommand{CommandID: id, WorkID: workID, Op: workbridgev1.WorkInputGapOp, DeliveryCount: 1, WorkInput: &input}
}

// TestAssistantCommandGoesThroughTheIntakeAndItsAckIsTheAnswer checks that a command with a typed input goes through the
// ordered intake when one is connected: the intake commits it, the ordinary transition does not run, and its accepted
// answer is the acknowledgement of the command.
func TestAssistantCommandGoesThroughTheIntakeAndItsAckIsTheAnswer(t *testing.T) {
	rg := newRig()
	rg.register(t)
	before := rg.st.applies
	journal := &assistantFakeJournal{}
	p := &fakeProjector{leased: []workstate.SiteCommand{assistantOwnerCommand(t, "cmd-1", 1)}}
	uc := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).WithAssistantIntake(NewAssistantIntake(journal, assistantTestClock{}))
	out, err := uc.Execute(t.Context(), workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Remote != nil || out.Acknowledged != 1 || journal.commands != 1 || rg.st.applies != before {
		t.Fatalf("intake: %+v, %v, commands %d, applies %d -> %d", out, err, journal.commands, before, rg.st.applies)
	}
	if len(p.acks) != 1 || p.acks[0].Outcome != workstate.AckAccepted || p.acks[0].CommandID != "cmd-1" || p.acks[0].WorkID != testWork().ID {
		t.Fatalf("acks %+v, want the accepted answer of the intake", p.acks)
	}
}

// TestAssistantCommandWithoutIntakeKeepsTheOrdinaryPath checks that without an intake a command with a typed input is applied
// as it was before: through the ordinary transition, and acknowledged on that path.
func TestAssistantCommandWithoutIntakeKeepsTheOrdinaryPath(t *testing.T) {
	rg := newRig()
	rg.register(t)
	before := rg.st.applies
	p := &fakeProjector{leased: []workstate.SiteCommand{assistantOwnerCommand(t, "cmd-2", 1)}}
	out, err := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).Execute(t.Context(), workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Remote != nil || out.Acknowledged != 1 || rg.st.applies != before+1 {
		t.Fatalf("ordinary path: %+v, %v, applies %d -> %d", out, err, before, rg.st.applies)
	}
	if len(p.acks) != 1 || p.acks[0].Outcome != workstate.AckAccepted {
		t.Fatalf("acks %+v, want accepted on the ordinary path", p.acks)
	}
}

// TestAssistantGapTombstoneIsAckedAccepted checks that a gap tombstone goes through the intake without a command and is
// acknowledged under its own command id.
func TestAssistantGapTombstoneIsAckedAccepted(t *testing.T) {
	rg := newRig()
	rg.register(t)
	journal := &assistantFakeJournal{}
	p := &fakeProjector{leased: []workstate.SiteCommand{assistantGapCommand(t, "gap-1", 1)}}
	uc := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).WithAssistantIntake(NewAssistantIntake(journal, assistantTestClock{}))
	out, err := uc.Execute(t.Context(), workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Acknowledged != 1 || journal.gaps != 1 || journal.commands != 0 {
		t.Fatalf("gap: %+v, %v, gaps %d, commands %d", out, err, journal.gaps, journal.commands)
	}
	if len(p.acks) != 1 || p.acks[0].Outcome != workstate.AckAccepted || p.acks[0].CommandID != "gap-1" || p.acks[0].Input == nil {
		t.Fatalf("acks %+v, want the gap accepted under its command id", p.acks)
	}
}

// TestAssistantIntakeFailureKeepsTheCommandLeased checks that a failure of the journal is not an acknowledgement: the command
// stays leased for Core to deliver again, and the pass goes on without a store error.
func TestAssistantIntakeFailureKeepsTheCommandLeased(t *testing.T) {
	rg := newRig()
	rg.register(t)
	journal := &assistantFakeJournal{err: errors.New("disk full")}
	p := &fakeProjector{leased: []workstate.SiteCommand{assistantOwnerCommand(t, "cmd-3", 1)}}
	uc := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).WithAssistantIntake(NewAssistantIntake(journal, assistantTestClock{}))
	out, err := uc.Execute(t.Context(), workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Remote == nil || out.Acknowledged != 0 || len(p.acks) != 0 {
		t.Fatalf("intake failure: %+v, %v, acks %+v; want a remote failure and no acknowledgement", out, err, p.acks)
	}
}

// TestAssistantRouteFailureDoesNotRefuseTheAcceptedCommand checks that the route of an accepted owner message receives the
// input, and that its failure is logged while the command stays accepted.
func TestAssistantRouteFailureDoesNotRefuseTheAcceptedCommand(t *testing.T) {
	rg := newRig()
	rg.register(t)
	route := &assistantFakeRoute{err: errors.New("route is down")}
	p := &fakeProjector{leased: []workstate.SiteCommand{assistantOwnerCommand(t, "cmd-4", 1)}}
	uc := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).
		WithAssistantIntake(NewAssistantIntake(&assistantFakeJournal{}, assistantTestClock{})).
		WithAssistantRoute(route, slog.New(slog.DiscardHandler))
	out, err := uc.Execute(t.Context(), workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Acknowledged != 1 || len(p.acks) != 1 || p.acks[0].Outcome != workstate.AckAccepted {
		t.Fatalf("route failure: %+v, %v, acks %+v; want the command accepted", out, err, p.acks)
	}
	if len(route.inputs) != 1 || route.inputs[0].CommandID != "cmd-4" {
		t.Fatalf("route received %+v, want the accepted owner message once", route.inputs)
	}
}

// TestAssistantAckCarriesTheReceiptOfItsInput checks that an accepted typed command is acknowledged with the receipt of the input
// it came with, which Core matches before it advances WorkSeq.
func TestAssistantAckCarriesTheReceiptOfItsInput(t *testing.T) {
	rg := newRig()
	rg.register(t)
	c := assistantOwnerCommand(t, "cmd-5", 1)
	p := &fakeProjector{leased: []workstate.SiteCommand{c}}
	uc := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).WithAssistantIntake(NewAssistantIntake(&assistantFakeJournal{}, assistantTestClock{}))
	if _, err := uc.Execute(t.Context(), workbridgev1.MaxCommandsPerPoll); err != nil {
		t.Fatal(err)
	}
	want := c.WorkInput.Origin
	if len(p.acks) != 1 || p.acks[0].Input == nil || p.acks[0].Input.InputID != want.InputID || p.acks[0].Input.WorkSeq != want.WorkSeq ||
		p.acks[0].Input.Digest != c.WorkInput.Digest || p.acks[0].Code != "" || p.acks[0].Reason != "" {
		t.Fatalf("acks %+v, want the receipt of input %q at seq %d", p.acks, want.InputID, want.WorkSeq)
	}
}

// TestTypedCommandRefusedByTheDomainStaysLeased checks that a refusal of the domain does not refuse a typed command: nothing is
// acknowledged, the failure is a remote one, and Core delivers the command again.
func TestTypedCommandRefusedByTheDomainStaysLeased(t *testing.T) {
	rg := newRig()
	rg.register(t)
	journal := &assistantFakeJournal{refusal: "conflict"}
	p := &fakeProjector{leased: []workstate.SiteCommand{assistantOwnerCommand(t, "cmd-6", 1)}}
	uc := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).WithAssistantIntake(NewAssistantIntake(journal, assistantTestClock{}))
	out, err := uc.Execute(t.Context(), workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Remote == nil || out.Acknowledged != 0 || len(p.acks) != 0 || journal.commands != 1 {
		t.Fatalf("domain refusal: %+v, %v, commands %d, acks %+v; want a remote failure and no acknowledgement", out, err, journal.commands, p.acks)
	}
}

// TestMalformedTypedCommandIsNotRefused checks that an input whose digest does not match its command is not refused: the command
// stays leased and nothing is acknowledged.
func TestMalformedTypedCommandIsNotRefused(t *testing.T) {
	rg := newRig()
	rg.register(t)
	c := assistantOwnerCommand(t, "cmd-7", 1)
	c.Args = json.RawMessage(`{"text":"another text"}`)
	p := &fakeProjector{leased: []workstate.SiteCommand{c}}
	uc := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).WithAssistantIntake(NewAssistantIntake(&assistantFakeJournal{}, assistantTestClock{}))
	out, err := uc.Execute(t.Context(), workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Remote == nil || out.Acknowledged != 0 || len(p.acks) != 0 {
		t.Fatalf("malformed typed command: %+v, %v, acks %+v; want a remote failure and no acknowledgement", out, err, p.acks)
	}
}

// TestGapOperationWithoutItsInputIsStillRefused checks that a gap operation without its typed input keeps the refusal of the
// ordinary commands, so that it is not delivered again.
func TestGapOperationWithoutItsInputIsStillRefused(t *testing.T) {
	rg := newRig()
	rg.register(t)
	c := workstate.SiteCommand{CommandID: "gap-2", WorkID: testWork().ID, Op: workbridgev1.WorkInputGapOp, Args: json.RawMessage(`{}`), DeliveryCount: 1}
	p := &fakeProjector{leased: []workstate.SiteCommand{c}}
	uc := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).WithAssistantIntake(NewAssistantIntake(&assistantFakeJournal{}, assistantTestClock{}))
	out, err := uc.Execute(t.Context(), workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Acknowledged != 1 || len(p.acks) != 1 || p.acks[0].Outcome != workstate.AckRefused {
		t.Fatalf("gap without input: %+v, %v, acks %+v; want a refusal", out, err, p.acks)
	}
}
