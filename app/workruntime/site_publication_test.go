package workruntime

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// publicationFakeJournal is the assistant journal of these tests with the publication outcome. It records the receipts it is given and
// answers the exact acknowledgement of each, unless err or answer is set.
type publicationFakeJournal struct {
	*assistantFakeJournal
	receipts []workbridgev1.RejectedReceipt
	err      error
	answer   *workbridgev1.WorkPublicationAck
}

func (j *publicationFakeJournal) ApplyWorkPublicationRejection(_ context.Context, r workbridgev1.RejectedReceipt) (workbridgev1.WorkPublicationAck, error) {
	j.receipts = append(j.receipts, r)
	if j.err != nil {
		return workbridgev1.WorkPublicationAck{}, j.err
	}
	if j.answer != nil {
		return *j.answer, nil
	}
	return publicationAckOf(r)
}

// publicationAckOf confirms the exact rejected receipt, as the journal does.
func publicationAckOf(r workbridgev1.RejectedReceipt) (workbridgev1.WorkPublicationAck, error) {
	digest, err := workleasev1.DigestOf(r)
	if err != nil {
		return workbridgev1.WorkPublicationAck{}, err
	}
	return workbridgev1.WorkPublicationAck{
		Header: wire.V1(), PublicationScope: r.PublicationScope, CandidateSeq: r.CandidateSeq, TextID: r.TextID,
		ExecutionRequestID: r.ExecutionRequestID, OutcomeRevision: r.OutcomeRevision, Disposition: r.Disposition, Digest: digest,
		Stage: "work_publication",
	}, nil
}

// rejectedReceiptOf is a valid rejected delivery of candidate seq of the test work.
func rejectedReceiptOf(seq int64) workbridgev1.RejectedReceipt {
	id := testWork().ID
	return workbridgev1.RejectedReceipt{
		Header: wire.V1(),
		WorkID: id, ContainerID: "container-1", ConversationID: "conversation-1", PublicationEpoch: 1, BindingSnapshotID: "binding-1",
		CandidateSeq: seq, TextID: "text-1", ExecutionRequestID: "exec-1",
		FinalActionKey: workleasev1.ActionKey{WorkID: id, ExecutionRequestID: "exec-1", NativeTurnID: "turn-1", CallID: "call-1"},
		RenderDigest:   workleasev1.Digest([]byte("preview")), OutcomeRevision: 1,
		Disposition: workbridgev1.RejectedDelivery, Reason: "render_mismatch",
	}
}

// publicationCommand is the command Core leases for a rejected publication of the test work.
func publicationCommand(r workbridgev1.RejectedReceipt) workstate.SiteCommand {
	return workstate.SiteCommand{
		CommandID: "rejected-test", WorkID: testWork().ID, Op: workbridgev1.WorkPublicationRejectedOp,
		Args: json.RawMessage("{}"), DeliveryCount: 1, PublicationRejection: &r,
	}
}

// TestPublicationRejectionIsAppliedByTheJournalAndAckedWithItsReceipt checks that a rejected publication goes to the journal of the
// assistant lane, outside the ordered intake, and that its acknowledgement carries exactly the receipt the journal stored.
func TestPublicationRejectionIsAppliedByTheJournalAndAckedWithItsReceipt(t *testing.T) {
	rg := newRig()
	rg.register(t)
	r := rejectedReceiptOf(1)
	journal := &publicationFakeJournal{assistantFakeJournal: &assistantFakeJournal{}}
	p := &fakeProjector{leased: []workstate.SiteCommand{publicationCommand(r)}}
	uc := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).WithAssistantIntake(NewAssistantIntake(journal, assistantTestClock{}))
	out, err := uc.Execute(t.Context(), workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Remote != nil || out.Acknowledged != 1 || len(journal.receipts) != 1 {
		t.Fatalf("publication rejection: %+v, %v, receipts %d", out, err, len(journal.receipts))
	}
	if journal.commands != 0 || journal.gaps != 0 {
		t.Fatalf("the rejection went through the ordered intake: commands %d, gaps %d", journal.commands, journal.gaps)
	}
	if len(p.acks) != 1 || p.acks[0].Outcome != workstate.AckAccepted || p.acks[0].Input != nil ||
		p.acks[0].Publication == nil || !p.acks[0].Publication.Matches(r) {
		t.Fatalf("acks %+v, want the accepted receipt of the journal", p.acks)
	}
}

// TestPublicationRejectionFailingInTheJournalStaysLeased checks that a failed journal is a remote failure: nothing is acknowledged.
func TestPublicationRejectionFailingInTheJournalStaysLeased(t *testing.T) {
	rg := newRig()
	rg.register(t)
	journal := &publicationFakeJournal{assistantFakeJournal: &assistantFakeJournal{}, err: errors.New("journal unavailable")}
	p := &fakeProjector{leased: []workstate.SiteCommand{publicationCommand(rejectedReceiptOf(1))}}
	uc := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).WithAssistantIntake(NewAssistantIntake(journal, assistantTestClock{}))
	out, err := uc.Execute(t.Context(), workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Remote == nil || out.Acknowledged != 0 || len(p.acks) != 0 {
		t.Fatalf("journal failure: %+v, %v, acks %+v; want a remote failure and no acknowledgement", out, err, p.acks)
	}
}

// TestPublicationRejectionAnsweredWithAnotherReceiptStaysLeased checks that an answer that is not the exact receipt is never
// acknowledged to Core.
func TestPublicationRejectionAnsweredWithAnotherReceiptStaysLeased(t *testing.T) {
	rg := newRig()
	rg.register(t)
	other, err := publicationAckOf(rejectedReceiptOf(2))
	if err != nil {
		t.Fatal(err)
	}
	journal := &publicationFakeJournal{assistantFakeJournal: &assistantFakeJournal{}, answer: &other}
	p := &fakeProjector{leased: []workstate.SiteCommand{publicationCommand(rejectedReceiptOf(1))}}
	uc := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).WithAssistantIntake(NewAssistantIntake(journal, assistantTestClock{}))
	out, err := uc.Execute(t.Context(), workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Remote == nil || out.Acknowledged != 0 || len(p.acks) != 0 {
		t.Fatalf("foreign answer: %+v, %v, acks %+v; want a remote failure and no acknowledgement", out, err, p.acks)
	}
}

// TestPublicationRejectionWithoutAssistantLaneIsRefusedAsUnsupported checks that a computer without the assistant lane refuses the
// rejection like any other unsupported operation.
func TestPublicationRejectionWithoutAssistantLaneIsRefusedAsUnsupported(t *testing.T) {
	rg := newRig()
	rg.register(t)
	p := &fakeProjector{leased: []workstate.SiteCommand{publicationCommand(rejectedReceiptOf(1))}}
	out, err := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).Execute(t.Context(), workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Remote != nil || out.Acknowledged != 1 || len(p.acks) != 1 ||
		p.acks[0].Outcome != workstate.AckRefused || p.acks[0].Code != "invalid" || p.acks[0].Publication != nil {
		t.Fatalf("without a lane: %+v, %v, acks %+v; want a refusal as unsupported", out, err, p.acks)
	}
}

// TestPublicationRejectionNeedsAJournalThatAppliesIt checks that a lane whose journal lacks the publication method does not
// acknowledge the rejection: it is a wiring fault, and the command stays leased.
func TestPublicationRejectionNeedsAJournalThatAppliesIt(t *testing.T) {
	rg := newRig()
	rg.register(t)
	p := &fakeProjector{leased: []workstate.SiteCommand{publicationCommand(rejectedReceiptOf(1))}}
	uc := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).WithAssistantIntake(NewAssistantIntake(&assistantFakeJournal{}, assistantTestClock{}))
	out, err := uc.Execute(t.Context(), workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Remote == nil || out.Acknowledged != 0 || len(p.acks) != 0 {
		t.Fatalf("journal without the method: %+v, %v, acks %+v; want a remote failure", out, err, p.acks)
	}
}
