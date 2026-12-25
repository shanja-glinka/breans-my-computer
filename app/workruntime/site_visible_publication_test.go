package workruntime

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// visibleFakeJournal is the assistant journal of these tests with the visible outcome. It records the receipts it is given and confirms
// each of them, unless err is set.
type visibleFakeJournal struct {
	*assistantFakeJournal
	confirmed []workconvv1.VisibleReceipt
	err       error
}

// ConfirmAssistantPublication records the receipt and answers err.
func (j *visibleFakeJournal) ConfirmAssistantPublication(_ context.Context, r workconvv1.VisibleReceipt) error {
	j.confirmed = append(j.confirmed, r)
	return j.err
}

// visibleReceiptOf is a valid visible publication of candidate seq of the test work.
func visibleReceiptOf(seq int64) workbridgev1.VisibleReceipt {
	return workbridgev1.VisibleReceipt{
		Header: wire.V1(),
		WorkID: testWork().ID, ContainerID: "container-1", ConversationID: "conversation-1", PublicationEpoch: 1, BindingSnapshotID: "binding-1",
		PublicationSeq: seq, CandidateSeq: seq, TextID: "text-1", Kind: workbridgev1.WorkFinal, MessageID: "message-1",
		RenderDigest: workleasev1.Digest([]byte("preview")), PublicationRevision: 1, ExecutionRequestID: "exec-1",
	}
}

// visibleCommandOf is the command Core leases for a visible publication of the test work.
func visibleCommandOf(r workbridgev1.VisibleReceipt) workstate.SiteCommand {
	return workstate.SiteCommand{
		CommandID: "visible-test", WorkID: testWork().ID, Op: workbridgev1.WorkPublicationVisibleOp,
		Args: json.RawMessage("{}"), DeliveryCount: 1, PublicationVisible: &r,
	}
}

// TestVisiblePublicationIsConfirmedByTheJournalAndAckedWithItsReceipt checks that a visible publication goes to the journal of the assistant
// lane, outside the ordered intake, and that its acknowledgement carries the receipt the journal confirmed.
func TestVisiblePublicationIsConfirmedByTheJournalAndAckedWithItsReceipt(t *testing.T) {
	rg := newRig()
	rg.register(t)
	r := visibleReceiptOf(1)
	journal := &visibleFakeJournal{assistantFakeJournal: &assistantFakeJournal{}}
	p := &fakeProjector{leased: []workstate.SiteCommand{visibleCommandOf(r)}}
	uc := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).WithAssistantIntake(NewAssistantIntake(journal, assistantTestClock{}))
	out, err := uc.Execute(t.Context(), workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Remote != nil || out.Acknowledged != 1 || len(journal.confirmed) != 1 {
		t.Fatalf("visible publication: %+v, %v, confirmed %d", out, err, len(journal.confirmed))
	}
	if journal.confirmed[0] != r {
		t.Fatalf("the journal confirmed %+v, want the delivered receipt", journal.confirmed[0])
	}
	if journal.commands != 0 || journal.gaps != 0 {
		t.Fatalf("the visible publication went through the ordered intake: commands %d, gaps %d", journal.commands, journal.gaps)
	}
	if len(p.acks) != 1 || p.acks[0].Outcome != workstate.AckAccepted || p.acks[0].Input != nil || p.acks[0].Publication != nil ||
		p.acks[0].Visible == nil || !p.acks[0].Visible.Matches(r) {
		t.Fatalf("acks %+v, want the accepted receipt of the journal", p.acks)
	}
}

// TestVisiblePublicationFailingInTheJournalStaysLeased checks that a failed journal is a remote failure: nothing is acknowledged.
func TestVisiblePublicationFailingInTheJournalStaysLeased(t *testing.T) {
	rg := newRig()
	rg.register(t)
	journal := &visibleFakeJournal{assistantFakeJournal: &assistantFakeJournal{}, err: errors.New("journal unavailable")}
	p := &fakeProjector{leased: []workstate.SiteCommand{visibleCommandOf(visibleReceiptOf(1))}}
	uc := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).WithAssistantIntake(NewAssistantIntake(journal, assistantTestClock{}))
	out, err := uc.Execute(t.Context(), workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Remote == nil || out.Acknowledged != 0 || len(p.acks) != 0 {
		t.Fatalf("journal failure: %+v, %v, acks %+v; want a remote failure and no acknowledgement", out, err, p.acks)
	}
}

// TestVisiblePublicationTheJournalCannotHoldIsHeldWithoutARemoteFailure checks that a receipt the journal does not hold, or one that
// conflicts with it, is neither acknowledged nor a remote failure, so it does not pause the commands of the host.
func TestVisiblePublicationTheJournalCannotHoldIsHeldWithoutARemoteFailure(t *testing.T) {
	for _, cause := range []error{workstate.ErrAssistantScope, workstate.ErrAssistantConflict} {
		rg := newRig()
		rg.register(t)
		journal := &visibleFakeJournal{assistantFakeJournal: &assistantFakeJournal{}, err: cause}
		p := &fakeProjector{leased: []workstate.SiteCommand{visibleCommandOf(visibleReceiptOf(1))}}
		uc := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).WithAssistantIntake(NewAssistantIntake(journal, assistantTestClock{}))
		out, err := uc.Execute(t.Context(), workbridgev1.MaxCommandsPerPoll)
		if err != nil || out.Remote != nil || out.Acknowledged != 0 || len(p.acks) != 0 {
			t.Fatalf("%v: %+v, %v, acks %+v; want a held command", cause, out, err, p.acks)
		}
	}
}

// TestVisiblePublicationOfAnotherWorkIsRefusedAsInvalid checks that a receipt of another work is never confirmed and is refused.
func TestVisiblePublicationOfAnotherWorkIsRefusedAsInvalid(t *testing.T) {
	rg := newRig()
	rg.register(t)
	r := visibleReceiptOf(1)
	r.WorkID = "other-work"
	journal := &visibleFakeJournal{assistantFakeJournal: &assistantFakeJournal{}}
	p := &fakeProjector{leased: []workstate.SiteCommand{visibleCommandOf(r)}}
	uc := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).WithAssistantIntake(NewAssistantIntake(journal, assistantTestClock{}))
	out, err := uc.Execute(t.Context(), workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Remote != nil || out.Acknowledged != 1 || len(journal.confirmed) != 0 ||
		len(p.acks) != 1 || p.acks[0].Outcome != workstate.AckRefused || p.acks[0].Code != "invalid" || p.acks[0].Visible != nil {
		t.Fatalf("foreign work: %+v, %v, confirmed %d, acks %+v; want a refusal as invalid", out, err, len(journal.confirmed), p.acks)
	}
}

// TestVisiblePublicationWithAMalformedReceiptIsRefusedAsInvalid checks that a receipt that does not validate is refused before the journal.
func TestVisiblePublicationWithAMalformedReceiptIsRefusedAsInvalid(t *testing.T) {
	rg := newRig()
	rg.register(t)
	r := visibleReceiptOf(1)
	r.TextID = ""
	journal := &visibleFakeJournal{assistantFakeJournal: &assistantFakeJournal{}}
	p := &fakeProjector{leased: []workstate.SiteCommand{visibleCommandOf(r)}}
	uc := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).WithAssistantIntake(NewAssistantIntake(journal, assistantTestClock{}))
	if out, err := uc.Execute(t.Context(), workbridgev1.MaxCommandsPerPoll); err != nil || out.Acknowledged != 1 || len(journal.confirmed) != 0 ||
		len(p.acks) != 1 || p.acks[0].Outcome != workstate.AckRefused || p.acks[0].Code != "invalid" {
		t.Fatalf("malformed receipt: %+v, %v, acks %+v; want a refusal as invalid", out, err, p.acks)
	}
}

// TestVisiblePublicationWithoutAssistantLaneIsRefusedAsUnsupported checks that a computer without the assistant lane refuses the visible
// publication like any other unsupported operation.
func TestVisiblePublicationWithoutAssistantLaneIsRefusedAsUnsupported(t *testing.T) {
	rg := newRig()
	rg.register(t)
	p := &fakeProjector{leased: []workstate.SiteCommand{visibleCommandOf(visibleReceiptOf(1))}}
	out, err := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).Execute(t.Context(), workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Remote != nil || out.Acknowledged != 1 || len(p.acks) != 1 ||
		p.acks[0].Outcome != workstate.AckRefused || p.acks[0].Code != "invalid" || p.acks[0].Visible != nil {
		t.Fatalf("without a lane: %+v, %v, acks %+v; want a refusal as unsupported", out, err, p.acks)
	}
}

// TestVisiblePublicationNeedsAJournalThatConfirmsIt checks that a lane whose journal lacks the visible method does not acknowledge the
// publication: it is a wiring fault, and the command stays leased.
func TestVisiblePublicationNeedsAJournalThatConfirmsIt(t *testing.T) {
	rg := newRig()
	rg.register(t)
	p := &fakeProjector{leased: []workstate.SiteCommand{visibleCommandOf(visibleReceiptOf(1))}}
	uc := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).WithAssistantIntake(NewAssistantIntake(&assistantFakeJournal{}, assistantTestClock{}))
	out, err := uc.Execute(t.Context(), workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Remote == nil || out.Acknowledged != 0 || len(p.acks) != 0 {
		t.Fatalf("journal without the method: %+v, %v, acks %+v; want a remote failure", out, err, p.acks)
	}
}
