package workruntime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// publicationRejectionJournal is the journal method that applies a rejected publication (IMPL-083 phase 4 L7). The journal of the assistant
// lane implements it; it is asserted here, so the intake journal keeps its own contract.
type publicationRejectionJournal interface {
	ApplyWorkPublicationRejection(context.Context, workconvv1.RejectedReceipt) (workconvv1.WorkPublicationAck, error)
}

// errPublicationJournal reports a lane whose journal cannot apply a rejected publication: a wiring fault, never an acknowledgement.
var errPublicationJournal = errors.New("assistant journal cannot apply a rejected publication")

// applyPublicationRejection applies a rejected publication that Core delivers outside WorkSeq, and acknowledges it with exactly the
// receipt the journal stored. Without the assistant lane the command is refused like any other unsupported op. A malformed receipt is
// refused as invalid. A failed journal, or an answer that is not the exact receipt, is a remote failure: nothing is acknowledged, the
// command stays leased, and Core delivers the rejection again.
func (uc *SiteCommands) applyPublicationRejection(ctx context.Context, c workstate.SiteCommand, ack workstate.CommandAck) (siteAnswer, error) {
	if uc.assistant == nil {
		return siteAnswer{ack: refusedAck(ack, "invalid", ErrUnsupportedOp)}, nil
	}
	if c.PublicationRejection == nil {
		return siteAnswer{ack: refusedAck(ack, "invalid", fmt.Errorf("publication rejection %q carries no receipt", c.CommandID))}, nil
	}
	receipt := *c.PublicationRejection
	if receipt.Validate() != nil || receipt.WorkID != c.WorkID {
		return siteAnswer{ack: refusedAck(ack, "invalid", fmt.Errorf("publication rejection %q is not a receipt of its work", c.CommandID))}, nil
	}
	journal, ok := uc.assistant.journal.(publicationRejectionJournal)
	if !ok {
		return siteAnswer{remote: errPublicationJournal}, nil
	}
	published, err := journal.ApplyWorkPublicationRejection(ctx, receipt)
	if err != nil {
		return uc.publicationNotApplied(ctx, c, "rejected", err), nil
	}
	if !published.Matches(receipt) {
		return siteAnswer{remote: fmt.Errorf("the journal answered a publication that is not the rejected receipt of %q", c.CommandID)}, nil
	}
	ack.Outcome = workstate.AckAccepted
	ack.Publication = &published
	return siteAnswer{ack: ack}, nil
}

// publicationVisibilityJournal is the journal method that confirms a visible publication (IMPL-083 phase 4 P3). The journal of the assistant lane
// implements it; it is asserted here, like the rejection method.
type publicationVisibilityJournal interface {
	ConfirmAssistantPublication(context.Context, workconvv1.VisibleReceipt) error
}

// errPublicationVisibilityJournal reports a lane whose journal cannot confirm a visible publication: a wiring fault, never an acknowledgement.
var errPublicationVisibilityJournal = errors.New("assistant journal cannot confirm a visible publication")

// applyPublicationVisible confirms a visible publication that Core delivers outside WorkSeq in the assistant journal, and acknowledges it
// with the receipt the journal confirmed. Without the assistant lane the command is refused like any other unsupported op. A malformed
// receipt, or one of another work, is refused as invalid. A failed journal is a remote failure: nothing is acknowledged, the command stays
// leased, and Core delivers the visible publication again.
func (uc *SiteCommands) applyPublicationVisible(ctx context.Context, c workstate.SiteCommand, ack workstate.CommandAck) (siteAnswer, error) {
	if uc.assistant == nil {
		return siteAnswer{ack: refusedAck(ack, "invalid", ErrUnsupportedOp)}, nil
	}
	if c.PublicationVisible == nil {
		return siteAnswer{ack: refusedAck(ack, "invalid", fmt.Errorf("visible publication %q carries no receipt", c.CommandID))}, nil
	}
	receipt := *c.PublicationVisible
	if receipt.Validate() != nil || receipt.WorkID != c.WorkID {
		return siteAnswer{ack: refusedAck(ack, "invalid", fmt.Errorf("visible publication %q is not a receipt of its work", c.CommandID))}, nil
	}
	journal, ok := uc.assistant.journal.(publicationVisibilityJournal)
	if !ok {
		return siteAnswer{remote: errPublicationVisibilityJournal}, nil
	}
	if err := journal.ConfirmAssistantPublication(ctx, receipt); err != nil {
		return uc.publicationNotApplied(ctx, c, "visible", err), nil
	}
	visible, err := workbridgev1.NewWorkVisibleAck(receipt)
	if err != nil {
		return siteAnswer{remote: err}, nil
	}
	ack.Outcome = workstate.AckAccepted
	ack.Visible = &visible
	return siteAnswer{ack: ack}, nil
}

// publicationNotApplied answers a publication outcome the journal did not apply. Nothing is acknowledged and Core delivers it again. A
// receipt the journal does not hold, or one that conflicts with what it holds, cannot be applied by a retry: it is held without a remote
// failure, so it does not slow the commands of the host down, and is logged at each delivery. Any other failure is a remote failure.
func (uc *SiteCommands) publicationNotApplied(ctx context.Context, c workstate.SiteCommand, outcome string, err error) siteAnswer {
	permanent := errors.Is(err, workstate.ErrAssistantScope) || errors.Is(err, workstate.ErrAssistantConflict)
	uc.assistantLog().WarnContext(ctx, "assistant publication: the publication outcome is not applied; it stays with Core and is delivered again",
		slog.String("command", c.CommandID), slog.String("outcome", outcome), slog.Bool("permanent", permanent), slog.String("error", err.Error()))
	if permanent {
		return siteAnswer{hold: true}
	}
	return siteAnswer{remote: err}
}
