package workruntime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// AssistantRoute takes an accepted owner message of a managed Work to the local representative turn (IMPL-083 phase 4). The
// same input comes back on a redelivery of its command, so the route must answer the same input the same way.
type AssistantRoute interface {
	// EnsureScope records the local grant of a scope the journal does not know yet, before the intake takes its first input.
	EnsureScope(ctx context.Context, scope workleasev1.WorkScope) error
	RouteOwnerInput(ctx context.Context, input workbridgev1.WorkInput, command workstate.SiteCommand) error
}

// WithAssistantRoute gives the commands of the site the route of accepted owner messages. A failed route is logged to log
// and never refuses the command it followed, which stays accepted. It returns uc.
func (uc *SiteCommands) WithAssistantRoute(route AssistantRoute, log *slog.Logger) *SiteCommands {
	uc.route, uc.routeLog = route, log
	return uc
}

// applyAssistantInput runs a command with a typed input through the ordered intake and returns the acknowledgement it earns.
// The intake commits the command and its cursor together, and an accepted command carries the receipt of its input, which Core
// matches before it advances WorkSeq. A failure of the intake, or a refusal of the domain, does not refuse a typed command: it
// keeps the command leased, so Core delivers it again and the intake answers its receipt (design §5.1).
func (uc *SiteCommands) applyAssistantInput(ctx context.Context, c workstate.SiteCommand, ack workstate.CommandAck) (siteAnswer, error) {
	var input workbridgev1.WorkInput
	if c.WorkInput != nil {
		input = *c.WorkInput
	}
	var command *workstate.SiteCommand
	if input.Gap == nil {
		command = &c
	}
	inputAck, answer, err := uc.assistant.Apply(ctx, input, command)
	if errors.Is(err, workstate.ErrAssistantScope) && uc.route != nil {
		// The first input of a scope: its local grant comes from the verified lease, then the same input is applied once more.
		if serr := uc.route.EnsureScope(ctx, input.Scope); serr != nil {
			return uc.intakeFailure(ctx, c, ack, errors.Join(err, serr))
		}
		inputAck, answer, err = uc.assistant.Apply(ctx, input, command)
	}
	if err != nil {
		return uc.intakeFailure(ctx, c, ack, err)
	}
	if input.Gap != nil {
		// A gap tombstone has no command of its own; the intake committed its cursor, so the command is accepted.
		ack.Outcome = workstate.AckAccepted
		ack.Input = &inputAck
		return siteAnswer{ack: ack}, nil
	}
	if answer.Outcome != workstate.AckAccepted && answer.Outcome != workstate.AckAlreadyAccepted {
		return uc.intakeFailure(ctx, c, ack, fmt.Errorf("the domain refused the input with code %q", answer.Code))
	}
	answer.Input = &inputAck
	uc.routeOwnerInput(ctx, input, c, answer.Outcome)
	return siteAnswer{ack: answer}, nil
}

// intakeFailure answers a failed intake of command c. A typed command is never refused: nothing is acknowledged, so the command
// stays leased and Core delivers it again, and only the reason is logged, without the input. A command without a typed input
// keeps the refusals of assistantFailure.
func (uc *SiteCommands) intakeFailure(ctx context.Context, c workstate.SiteCommand, ack workstate.CommandAck, err error) (siteAnswer, error) {
	if c.WorkInput == nil {
		return assistantFailure(ack, err)
	}
	uc.assistantLog().WarnContext(ctx, "assistant intake: the typed command is not acknowledged; it stays leased and Core delivers it again",
		slog.String("command", c.CommandID), slog.String("error", err.Error()))
	return siteAnswer{remote: err}, nil
}

// routeOwnerInput hands an accepted owner message, or the owner's linked reply to a question, to the route. A message that the intake
// refused, and every other kind of input, does not route.
func (uc *SiteCommands) routeOwnerInput(ctx context.Context, input workbridgev1.WorkInput, command workstate.SiteCommand, outcome string) {
	if uc.route == nil || input.Origin.SourceKind != workleasev1.OwnerMessage && input.Origin.SourceKind != workleasev1.LinkedReply ||
		(outcome != workstate.AckAccepted && outcome != workstate.AckAlreadyAccepted) {
		return
	}
	if err := uc.route.RouteOwnerInput(ctx, input, command); err != nil {
		uc.assistantLog().WarnContext(ctx, "assistant route: the accepted owner message is not routed; the command stays accepted",
			slog.String("command", input.CommandID), slog.String("error", err.Error()))
	}
}

// assistantLog returns the log of the assistant failures of the site, or the default logger when none was given.
func (uc *SiteCommands) assistantLog() *slog.Logger {
	if uc.routeLog != nil {
		return uc.routeLog
	}
	return slog.Default()
}

// assistantFailure maps a failure of the intake to the answer of its command. Malformed and conflicting inputs are refused
// as the other commands of the site are, a refusal of the domain keeps its code, and any other failure keeps the command
// leased so that Core asks again.
func assistantFailure(ack workstate.CommandAck, err error) (siteAnswer, error) {
	switch {
	case errors.Is(err, workleasev1.ErrInvalid), errors.Is(err, ErrUnsupportedOp):
		return siteAnswer{ack: refusedAck(ack, "invalid", err)}, nil
	case errors.Is(err, workstate.ErrFingerprintMismatch):
		return siteAnswer{ack: refusedAck(ack, "conflict", err)}, nil
	}
	if code, ok := workstate.RefusalCode(err); ok {
		return siteAnswer{ack: refusedAck(ack, code, err)}, nil
	}
	return siteAnswer{remote: err}, nil
}
