package workbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

var _ workstate.Projector = (*Bridge)(nil)

// PushEvents sends consecutive journal events of one work to the host route of the events, and returns Core's
// confirmed position. An empty batch is the keep-alive of the connection. An event without a payload is refused
// before any call, because it predates the projection payload and only a baseline can carry its state. The
// refusals binding_mismatch and bound_elsewhere come back as workstate.ErrBindingMismatch and
// workstate.ErrBoundElsewhere.
func (b *Bridge) PushEvents(ctx context.Context, workID string, events []workstate.JournalEvent) (workstate.PushAnswer, error) {
	if len(events) > workbridgev1.MaxBatchEvents {
		return workstate.PushAnswer{}, fmt.Errorf("push events of work %q: %d events exceed %d", workID, len(events), workbridgev1.MaxBatchEvents)
	}
	out := make([]workbridgev1.Event, 0, len(events))
	for _, e := range events {
		if len(e.Payload) == 0 {
			return workstate.PushAnswer{}, fmt.Errorf("push events of work %q: event %d has no payload", workID, e.Seq)
		}
		out = append(out, workbridgev1.Event{
			Seq: e.Seq, Kind: e.Kind, ItemID: e.ItemID, CommandRef: e.CommandRef, Origin: e.Origin,
			At: e.At, Payload: json.RawMessage(e.Payload), Digest: e.Digest,
		})
	}
	req := workbridgev1.HostEventsRequest{Header: wire.V1(), WorkID: workID, Events: out}
	var resp workbridgev1.EventsResponse
	if err := b.post(ctx, workbridgev1.HostEventsPathFormat, req, &resp); err != nil {
		switch {
		case isCode(err, workbridgev1.CodeBindingMismatch):
			return workstate.PushAnswer{}, fmt.Errorf("push events of work %q: %w", workID, workstate.ErrBindingMismatch)
		case isCode(err, workbridgev1.CodeBoundElsewhere):
			return workstate.PushAnswer{}, fmt.Errorf("push events of work %q: %w", workID, workstate.ErrBoundElsewhere)
		}
		return workstate.PushAnswer{}, fmt.Errorf("push events of work %q: %w", workID, err)
	}
	if resp.WorkID != workID {
		return workstate.PushAnswer{}, fmt.Errorf("push events of work %q: core answered work %q", workID, resp.WorkID)
	}
	if err := confirmStaged(ctx, b.states, events, resp); err != nil {
		return workstate.PushAnswer{}, fmt.Errorf("push events of work %q: %w", workID, err)
	}
	return workstate.PushAnswer{ConfirmedSeq: resp.ConfirmedSeq, ResyncFrom: resp.ResyncFrom, NeedBaseline: resp.NeedBaseline, AwaitingJournalCheckpoint: resp.AwaitingJournalCheckpoint}, nil
}

// PollCommands leases up to limit site commands of the works bound to this host. The limit must be between 1 and
// workbridgev1.MaxCommandsPerPoll.
//
// While the command wait is on (IMPL-083 phase 2), Core holds the request until a command is ready or workbridgev1.MaxWaitMS passes. A
// refusal of such a request by a Core that does not know the wait turns the wait off until the process restarts, and the same
// poll is asked again at once without it (design D4).
//
// The poll also reports the works whose events Core does not accept (IMPL-119). A Core that refuses the report gets the poll again
// without it, and the report is off until the process restarts.
func (b *Bridge) PollCommands(ctx context.Context, limit int) ([]workstate.SiteCommand, error) {
	if limit < 1 || limit > workbridgev1.MaxCommandsPerPoll {
		return nil, fmt.Errorf("poll site commands: limit %d is outside 1 to %d", limit, workbridgev1.MaxCommandsPerPoll)
	}
	wait := workbridgev1.MaxWaitMS
	if b.commandWaitOff.Load() {
		wait = 0
	}
	stalled := b.reportedStalls()
	resp, err := b.pollCommands(ctx, limit, wait, stalled)
	if len(stalled) > 0 && waitRefused(err) {
		stalled = nil
		if resp, err = b.pollCommands(ctx, limit, wait, nil); err == nil {
			b.stallReportOff.Store(true)
		}
	}
	if err != nil && wait > 0 && waitRefused(err) {
		b.commandWaitOff.Store(true)
		resp, err = b.pollCommands(ctx, limit, 0, stalled)
	}
	if err != nil {
		return nil, fmt.Errorf("poll site commands: %w", err)
	}
	out := make([]workstate.SiteCommand, 0, len(resp.Commands))
	for _, c := range resp.Commands {
		// A delivery count below one is a malformed answer of Core: the command is not handed out, and the pass asks again.
		if c.DeliveryCount < 1 {
			return nil, fmt.Errorf("poll site commands: core answered command %q with delivery count %d", c.CommandID, c.DeliveryCount)
		}
		out = append(out, workstate.SiteCommand{
			CommandID: c.CommandID, WorkID: c.WorkID, Op: c.Op, Args: c.Args, CreatedAt: c.CreatedAt,
			DeliveryCount: c.DeliveryCount, NativeNotAfter: c.NativeNotAfter, WorkInput: c.WorkInput,
			PublicationRejection: c.PublicationRejection,
			PublicationVisible:   c.PublicationVisible,
		})
	}
	return out, nil
}

// AckCommand reports the outcome of one leased command to Core. The answer must name the same command.
func (b *Bridge) AckCommand(ctx context.Context, ack workstate.CommandAck) error {
	req := workbridgev1.HostAckRequest{
		Header:    wire.V1(),
		CommandID: ack.CommandID, WorkID: ack.WorkID, Outcome: ack.Outcome, Code: ack.Code, Reason: ack.Reason,
	}
	if ack.Input != nil {
		// A typed command is acknowledged with the receipt of its input, which Core matches before it advances WorkSeq.
		req.WorkContractVersion = workbridgev1.WorkCommandVersion
		req.InputAck = ack.Input
	}
	if ack.Publication != nil {
		// A rejected publication is acknowledged with the receipt the journal kept, which Core matches before it clears its outbox.
		req.WorkContractVersion = workbridgev1.WorkCommandVersion
		req.PublicationAck = ack.Publication
	}
	if ack.Visible != nil {
		// A visible publication is acknowledged with the receipt the journal confirmed, which Core matches before it clears its forward.
		req.WorkContractVersion = workbridgev1.WorkCommandVersion
		req.VisibleAck = ack.Visible
	}
	var resp workbridgev1.AckResponse
	if err := b.post(ctx, workbridgev1.HostAckPathFormat, req, &resp); err != nil {
		return fmt.Errorf("acknowledge command %q: %w", ack.CommandID, err)
	}
	if resp.CommandID != ack.CommandID {
		return fmt.Errorf("core answered command %q for %q", resp.CommandID, ack.CommandID)
	}
	return nil
}

// isCode reports whether err carries a wire error with the code.
func isCode(err error, code wire.Code) bool {
	var we *wire.Error
	return errors.As(err, &we) && we.Code == code
}
