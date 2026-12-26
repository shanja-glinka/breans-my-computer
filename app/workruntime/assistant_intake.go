package workruntime

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// AssistantIntakeJournal commits ordered metadata and an ordinary Work transition together.
type AssistantIntakeJournal interface {
	ApplyWorkInput(context.Context, workbridgev1.WorkInput) (workbridgev1.WorkInputAck, error)
	ApplyAssistantCommand(context.Context, workbridgev1.WorkInput, string, workstate.Transition) (workbridgev1.WorkInputAck, workstate.Receipt, error)
}

// AssistantClaimJournal applies an owner message and claims its item for the local lane in the same transaction (IMPL-083 phase 4 L4W).
type AssistantClaimJournal interface {
	ApplyAssistantClaim(context.Context, workbridgev1.WorkInput, string, workstate.Transition, workstate.LocalClaim) (workbridgev1.WorkInputAck, workstate.Receipt, error)
}

// AssistantIntake applies Workcore's ordered human ingress after authentication by the Bridge adapter.
type AssistantIntake struct {
	journal AssistantIntakeJournal
	clock   ports.Clock
	claims  AssistantClaimJournal
}

// WithLocalClaims makes an accepted owner message of an item claim that item for the local lane, when the journal can, so the
// general schedule does not start it before the route of the lane (IMPL-083 phase 4 L4W). Use it only where the route runs: a claim
// nobody routes holds its item until the claim expires. It returns uc.
func (uc *AssistantIntake) WithLocalClaims() *AssistantIntake {
	if j, ok := uc.journal.(AssistantClaimJournal); ok {
		uc.claims = j
	}
	return uc
}

// NewAssistantIntake wires the ordered command journal.
func NewAssistantIntake(journal AssistantIntakeJournal, clock ports.Clock) *AssistantIntake {
	return &AssistantIntake{journal: journal, clock: clock}
}

// Apply accepts the command that accompanied an ordered input, or an exact gap without a command.
func (uc *AssistantIntake) Apply(ctx context.Context, input workbridgev1.WorkInput, command *workstate.SiteCommand) (workbridgev1.WorkInputAck, workstate.CommandAck, error) {
	if wire.CheckVersion(input.V) != nil || input.Validate() != nil || (input.Gap != nil) != (command == nil) ||
		checkDispatch(input, command) != nil {
		return workbridgev1.WorkInputAck{}, workstate.CommandAck{}, workleasev1.ErrInvalid
	}
	if command == nil {
		ack, err := uc.journal.ApplyWorkInput(ctx, input)
		return ack, workstate.CommandAck{}, err
	}
	p, err := uc.prepareHumanInput(ctx, input, *command)
	if err != nil {
		return workbridgev1.WorkInputAck{}, workstate.CommandAck{}, err
	}
	var ack workbridgev1.WorkInputAck
	var rec workstate.Receipt
	if claim, ok := uc.claimOf(input, *command); ok {
		ack, rec, err = uc.claims.ApplyAssistantClaim(ctx, input, p.fingerprint, p.transition, claim)
	} else {
		ack, rec, err = uc.journal.ApplyAssistantCommand(ctx, input, p.fingerprint, p.transition)
	}
	if err != nil {
		return workbridgev1.WorkInputAck{}, workstate.CommandAck{}, err
	}
	outcome := workstate.CommandAck{WorkID: command.WorkID, CommandID: command.CommandID}
	switch {
	case rec.Refusal != "":
		outcome = refusedAck(outcome, rec.Refusal, refusalError(rec.Refusal, work.State{}, ""))
	case rec.Applied && rec.Replayed:
		outcome.Outcome = workstate.AckAlreadyAccepted
	case rec.Applied:
		outcome.Outcome = workstate.AckAccepted
	default:
		return workbridgev1.WorkInputAck{}, workstate.CommandAck{}, workleasev1.ErrInvalid
	}
	return ack, outcome, nil
}

// claimOf returns the local claim of an owner message of an item, when the intake claims.
func (uc *AssistantIntake) claimOf(input workbridgev1.WorkInput, command workstate.SiteCommand) (workstate.LocalClaim, bool) {
	if uc.claims == nil {
		return workstate.LocalClaim{}, false
	}
	claim, err := ownerInputClaim(input, command)
	return claim, err == nil
}

func (uc *AssistantIntake) prepareHumanInput(ctx context.Context, input workbridgev1.WorkInput, c workstate.SiteCommand) (prepared, error) {
	if checkSiteCommand(c) != nil || c.WorkID != input.Scope.WorkID || c.CommandID != input.CommandID {
		return prepared{}, workleasev1.ErrInvalid
	}
	ref := sitePrefix + c.CommandID
	op, err := siteInput(c.Op, ref, c.Args)
	if err != nil {
		return prepared{}, err
	}
	actor := input.Origin.OriginalAuthor
	var directItem string
	switch message := op.(type) {
	case work.AcceptMessageInput:
		if actor != input.Scope.OwnerID && message.AuthorID != actor ||
			message.AuthorID != "" && message.AuthorID != actor {
			return prepared{}, work.ErrForbidden
		}
		if err := linkReplyResult(ctx, uc.journal, c.WorkID, &message); err != nil {
			return prepared{}, err
		}
		op = message
		switch input.Origin.SourceKind {
		case workleasev1.OwnerMessage:
			if message.ReplyToQuestionID != "" || (input.ItemID != "" && message.ItemID != input.ItemID) {
				return prepared{}, workleasev1.ErrInvalid
			}
			if actor == input.Scope.OwnerID && message.AddressedTo == "" && message.Reply == nil {
				directItem = message.ItemID
			}
		case workleasev1.LinkedReply:
			if message.ReplyToQuestionID != input.QuestionID {
				return prepared{}, workleasev1.ErrInvalid
			}
		default:
			return prepared{}, workleasev1.ErrInvalid
		}
	case work.AnswerInput:
		if input.Origin.SourceKind != workleasev1.LinkedReply || message.QuestionID != input.QuestionID || actor != input.Scope.OwnerID {
			return prepared{}, workleasev1.ErrInvalid
		}
	default:
		return prepared{}, ErrUnsupportedOp
	}
	p, err := bindOp(op, ref, actor, threadcore.OriginHuman, input.Scope.OwnerID, nowMs(uc.clock))
	if err != nil {
		return prepared{}, err
	}
	apply := p.transition
	p.transition = func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		siteAuthor, err := siteActor(st.Work, op)
		if err != nil || siteAuthor != actor {
			return st, nil, nil, work.ErrForbidden
		}
		if input.QuestionID != "" && !workQuestionBelongsTo(st, input.QuestionID, input.ItemID) {
			return st, nil, nil, work.ErrNotFound
		}
		return apply(st)
	}
	return p.settle(settleEnv{ref: ref, origin: threadcore.OriginHuman, nowMs: nowMs(uc.clock), directRepresentativeItemID: directItem}), nil
}

// checkDispatch binds a typed input to the exact command it arrived with: the dispatch digest covers the command id, work, op and
// argument bytes. A typed input without its command is malformed, and an untyped (legacy) input has nothing to bind.
func checkDispatch(input workbridgev1.WorkInput, command *workstate.SiteCommand) error {
	if input.WorkContractVersion != workbridgev1.WorkCommandVersion {
		if command == nil || input.WorkContractVersion == 0 {
			return nil
		}
		return workleasev1.ErrInvalid
	}
	if command == nil {
		return workleasev1.ErrInvalid
	}
	digest, err := workbridgev1.Command{CommandID: command.CommandID, WorkID: command.WorkID, Op: command.Op, Args: command.Args}.DispatchDigest()
	if err != nil || digest != input.DispatchDigest {
		return workleasev1.ErrInvalid
	}
	return nil
}

func workQuestionBelongsTo(st work.State, questionID, itemID string) bool {
	for _, question := range st.Questions {
		if question.ID == questionID {
			return question.ItemID == itemID
		}
	}
	return false
}
