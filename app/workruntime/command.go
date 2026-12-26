package workruntime

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// ErrUnsupportedOp reports a CommandRequest whose Op is not one of the work inputs that
// Command applies.
var ErrUnsupportedOp = errors.New("workruntime: command operation is not supported")

// CommandRequest is one owner or actor command of a work. Actor is the person or agent
// that sends the command. Op is one of the input values of package work that Command
// applies: AcceptMessageInput, AssignInput, AskInput, AnswerInput, DelegateInput,
// ProposeHandoverInput, AcceptHandoverInput, AcceptResultInput, StopInput,
// ConfirmStoppedInput, ClarifyInput, ReconcileInput or RecordConditionInput. CommandID becomes the command reference of
// the operation and Origin its origin.
type CommandRequest struct {
	WorkID    string
	CommandID string
	Actor     string
	Origin    threadcore.Origin
	Op        any
	fromSite  bool
}

// CommandResult is the answer to one command: the receipt the store kept for it and the
// state of the work after it. A refusal is decided on this state, so it is the state the
// caller reads the current item from.
type CommandResult struct {
	Receipt workstate.Receipt
	State   work.State
}

// Command applies one owner or actor command to a work. It is the one entry point of the
// work operations for every caller, the CLI and the MCP tool included. A command that was
// applied before under the same id returns its receipt without a second transition, and
// the same id with another payload is refused by the store. A domain refusal comes back
// as an error that errors.Is matches; a stale revision comes back as work.StaleRevisionError
// that carries the current item.
type Command struct {
	trees TrialTrees
	store workstate.Store
	clock ports.Clock
	facts *AttemptFacts
}

// NewCommand wires the scenario to the store of the works.
func NewCommand(store workstate.Store) *Command {
	return &Command{store: store}
}

// WithClock gives the scenario the clock of the host: a question then carries the time it was asked at, from which an
// internal question is overdue after the answer window of the work, and Settle judges the deadlines of the work at that
// time (K122). Without a clock the command carries no time and no deadline is judged. It returns uc.
func (uc *Command) WithClock(c ports.Clock) *Command {
	uc.clock = c
	return uc
}

// WithAttemptFacts gives the word of the owner about an interrupted attempt the proof of the end of its run (D-245). Without it the task goes on at
// once. It returns uc.
func (uc *Command) WithAttemptFacts(facts *AttemptFacts) *Command {
	uc.facts = facts
	return uc
}

// Execute applies req and returns its result. An operation that names an actor takes the
// command actor when the field is empty, and is refused with work.ErrForbidden before the
// store when it names another one. Operations without such a field do not check the actor.
func (uc *Command) Execute(ctx context.Context, req CommandRequest) (CommandResult, error) {
	if err := checkIDs(req.WorkID, req.CommandID); err != nil {
		return CommandResult{}, err
	}
	if req.Actor == "" {
		return CommandResult{}, fmt.Errorf("%w: a command needs an actor", work.ErrInvalid)
	}
	if err := refuseReserved(req.Actor); err != nil {
		return CommandResult{}, err
	}
	// A service actor (the cooperator, the ambient) acts only from the run of its own turn, through the trusted
	// preparation of an action. A command that comes in from outside never names one, whatever its origin says.
	if strings.HasPrefix(req.Actor, work.ServiceIDPrefix) {
		return CommandResult{}, fmt.Errorf("%w: %q is a service participant and acts only in its own turn", work.ErrForbidden, req.Actor)
	}
	if answer, ok := req.Op.(work.AnswerInput); ok && answer.SourceSheetID != "" && !req.fromSite {
		return CommandResult{}, fmt.Errorf("%w: form provenance requires a Core command", work.ErrForbidden)
	}
	if found, ok := req.Op.(work.ReconcileInput); ok && uc.facts != nil {
		// The word of the owner says what became of the action, never that the run is over: that is for the computer to prove (D-245).
		evidence, err := uc.facts.reconciled(ctx, uc.store, req.WorkID, found.ExecutionRequestID)
		if err != nil {
			return CommandResult{}, err
		}
		found.RunEvidence = evidence
		req.Op = found
	}
	p, err := prepareOpAt(req.Op, req.CommandID, req.Actor, req.Origin, uc.ownerOf(ctx, req), nowMs(uc.clock))
	if err != nil {
		return CommandResult{}, err
	}
	// Reconciliation of a late result can submit the final owner-facing
	// report directly, without another agent turn to record the trial tree.
	switch req.Op.(type) {
	case work.AcceptResultInput, work.ReconcileInput:
		p.transition = trialTree(ctx, uc.store, req.WorkID, uc.trees).wrap(p.transition)
	}
	return commit(ctx, uc.store, req.WorkID, req.CommandID, p)
}

// checkIDs rejects a command without a work or a command id before it reaches the store.
func checkIDs(workID, commandID string) error {
	if workID == "" || commandID == "" {
		return fmt.Errorf("%w: a command needs a work id and a command id", work.ErrInvalid)
	}
	return nil
}

// prepareOp binds the operation of a command to its command reference and origin. An
// operation that names an actor takes the command actor or refuses another one.
func prepareOp(op any, ref, actor string, origin threadcore.Origin) (prepared, error) {
	return prepareOpFor(op, ref, actor, origin, "")
}

// ownerOf returns the owner of the work of an assignment, or an empty string for any other operation and for a work
// the store does not know. Only the fingerprint of an assignment depends on it (see prepareOpFor).
func (uc *Command) ownerOf(ctx context.Context, req CommandRequest) string {
	if _, ok := req.Op.(work.AssignInput); !ok {
		return ""
	}
	st, err := uc.store.Load(ctx, req.WorkID)
	if err != nil {
		return ""
	}
	return st.Work.OwnerID
}

// prepareOpFor is prepareOp for a caller that knows the owner of the work. An assignment stored before it named its
// actor has a fingerprint without one, and a repeat of that command must still replay its receipt, so the actor of the
// owner stays out of the fingerprint. The actor of anyone else is part of it: a repeat under another actor then
// finds another fingerprint and is refused, and never receives the receipt of the owner.
func prepareOpFor(op any, ref, actor string, origin threadcore.Origin, ownerID string) (prepared, error) {
	return prepareOpAt(op, ref, actor, origin, ownerID, 0)
}

// prepareOpAt is prepareOpFor for a command received at nowMs milliseconds of the clock of the host; zero is no time. The
// transition of the command ends with Settle (settled), so the signals follow the operation in the same transaction.
func prepareOpAt(op any, ref, actor string, origin threadcore.Origin, ownerID string, nowMs int64) (prepared, error) {
	p, err := bindOp(op, ref, actor, origin, ownerID, nowMs)
	if err != nil {
		return prepared{}, err
	}
	return p.settle(settleEnv{ref: ref, origin: origin, nowMs: nowMs}), nil
}

// bindOp binds the operation of a command to the transition of the domain that applies it, without the step that follows.
func bindOp(op any, ref, actor string, origin threadcore.Origin, ownerID string, nowMs int64) (prepared, error) {
	switch in := op.(type) {
	case work.AcceptMessageInput:
		in.CommandRef, in.Origin = ref, origin
		if err := takeActor(&in.AuthorID, actor); err != nil {
			return prepared{}, err
		}
		return bind("AcceptMessage", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.AcceptMessage(in)
		})
	case work.SettleFileInput:
		// The computer settles a file of a message: the outcome of its transfer, no decision of a person.
		in.CommandRef, in.Origin = ref, origin
		return bind("SettleFile", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.SettleFile(in)
		})
	case work.SettleOutFileInput:
		// The computer settles a file of its own text: whether Core holds the bytes, no decision of a person.
		in.CommandRef, in.Origin = ref, origin
		return bind("SettleOutFile", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.SettleOutFile(in)
		})
	case work.AssignInput:
		in.CommandRef, in.Origin = ref, origin
		if err := takeActor(&in.ActorID, actor); err != nil {
			return prepared{}, err
		}
		fingerprinted := in
		if ownerID != "" && fingerprinted.ActorID == ownerID {
			fingerprinted.ActorID = ""
		}
		return bind("Assign", fingerprinted, in.ItemID, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.Assign(in)
		})
	case work.AskInput:
		in.CommandRef, in.Origin = ref, origin
		return bind("Ask", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			// A question to a participant other than the representative opens the inbox item of the addressee when
			// it has none; the id derives from the command reference like every id a command creates. It is set here
			// and not in the payload, so the fingerprint of a command stays as it was.
			run := in
			if !internalAskAllowed(s, run.ExecutionRequestID) {
				// An attempt of before cooperation asks the person, whoever the command names (F1): a Core that
				// predates it would publish an internal question to the person.
				run.AddressedTo, run.InboxItemID = "", ""
			}
			if run.InboxItemID == "" && run.AddressedTo != "" && run.AddressedTo != s.Work.RepresentativeID && s.NeedsInbox(run.AddressedTo) {
				run.InboxItemID = workids.Derived("inbox-", ref)
			}
			// The time is the one of the host and not of the payload, so the fingerprint of a command stays as it was;
			// an internal question keeps it as the time it was asked at (S4).
			run.NowMs = nowMs
			return s.Ask(run)
		})
	case work.AnswerInput:
		in.CommandRef, in.Origin = ref, origin
		if err := takeActor(&in.AuthorID, actor); err != nil {
			return prepared{}, err
		}
		return bind("Answer", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.Answer(in)
		})
	case work.DelegateInput:
		in.CommandRef, in.Origin = ref, origin
		return bind("Delegate", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.Delegate(in)
		})
	case work.ProposeHandoverInput:
		in.CommandRef, in.Origin = ref, origin
		if err := takeActor(&in.ActorID, actor); err != nil {
			return prepared{}, err
		}
		return bind("ProposeHandover", in, in.ItemID, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.ProposeHandover(in)
		})
	case work.AcceptHandoverInput:
		in.CommandRef, in.Origin = ref, origin
		if err := takeActor(&in.ActorID, actor); err != nil {
			return prepared{}, err
		}
		return bind("AcceptHandover", in, in.ItemID, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.AcceptHandover(in)
		})
	case work.MoreReviewInput:
		in.CommandRef, in.Origin = ref, origin
		if err := takeActor(&in.ActorID, actor); err != nil {
			return prepared{}, err
		}
		return bind("MoreReview", in, in.ItemID, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.MoreReview(in)
		})
	case work.RetryItemInput:
		// Only the owner starts a failed task again this way: the domain refuses any other actor.
		in.CommandRef, in.Origin = ref, origin
		if err := takeActor(&in.ActorID, actor); err != nil {
			return prepared{}, err
		}
		return bind("RetryItem", in, in.ItemID, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.RetryItem(in)
		})
	case work.AcceptResultInput:
		in.CommandRef, in.Origin = ref, origin
		if err := takeActor(&in.ActorID, actor); err != nil {
			return prepared{}, err
		}
		return bind("AcceptResult", in, in.ItemID, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.AcceptResult(in)
		})
	case work.StopInput:
		in.CommandRef, in.Origin = ref, origin
		if err := takeActor(&in.ActorID, actor); err != nil {
			return prepared{}, err
		}
		return bind("Stop", in, in.ItemID, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.Stop(in)
		})
	case work.StopWorkInput:
		// Only the owner stops the whole work (the owner deleted its conversation): the domain refuses any other actor.
		in.CommandRef, in.Origin = ref, origin
		if err := takeActor(&in.ActorID, actor); err != nil {
			return prepared{}, err
		}
		return bind("StopWork", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.StopWork(in)
		})
	case work.ResumeWorkInput:
		// Only the owner lifts the hold of the work (OQ-34): the domain refuses any other actor.
		in.CommandRef, in.Origin = ref, origin
		if err := takeActor(&in.ActorID, actor); err != nil {
			return prepared{}, err
		}
		return bind("ResumeWork", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.ResumeWork(in)
		})
	case work.PauseCooperatorInput:
		// Only the owner pauses the cooperator: the domain refuses any other actor.
		in.CommandRef, in.Origin = ref, origin
		if err := takeActor(&in.ActorID, actor); err != nil {
			return prepared{}, err
		}
		return bind("PauseCooperator", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.PauseCooperator(in)
		})
	case work.ResumeCooperatorInput:
		in.CommandRef, in.Origin = ref, origin
		if err := takeActor(&in.ActorID, actor); err != nil {
			return prepared{}, err
		}
		return bind("ResumeCooperator", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.ResumeCooperator(in)
		})
	case work.ConfirmStoppedInput:
		in.CommandRef, in.Origin = ref, origin
		return bind("ConfirmStopped", in, "", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.ConfirmStopped(in)
		})
	case work.ClarifyInput:
		in.CommandRef, in.Origin = ref, origin
		if err := takeActor(&in.ActorID, actor); err != nil {
			return prepared{}, err
		}
		return bind("Clarify", in, in.ItemID, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return s.Clarify(in)
		})
	case work.RecordConditionInput:
		in.CommandRef, in.Origin = ref, origin
		if err := takeActor(&in.ActorID, actor); err != nil {
			return prepared{}, err
		}
		// The id of the condition derives from the command reference like every id a command creates, so a repeat names
		// the same condition. It is set in the transition and not in the payload, so the fingerprint is the command's.
		return bind("RecordCondition", in, in.RootItemID, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			run := in
			if run.ConditionID == "" {
				run.ConditionID = workids.Derived("cond-", ref)
			}
			return s.RecordCondition(run)
		})
	case work.ReconcileInput:
		in.CommandRef, in.Origin = ref, origin
		if err := takeActor(&in.ActorID, actor); err != nil {
			return prepared{}, err
		}
		return bind("Reconcile", in, in.ItemID, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
			// A happened finding of a role that has a reviewer creates the review item, whose id derives from the
			// command reference like the id of a review after a result: a repeat of the command names the same item.
			// The id is set here and not in the payload, so the fingerprint of a command stays as it was.
			run := in
			if run.ReviewItemID == "" && run.Finding == work.FindingHappened && s.NeedsReview(run.ExecutionRequestID) {
				run.ReviewItemID = workids.Derived("rev-", ref)
			}
			return s.Reconcile(run)
		})
	default:
		return prepared{}, fmt.Errorf("%w: %T", ErrUnsupportedOp, op)
	}
}

// takeActor sets an empty actor field to the actor of the command and refuses a field that
// names another actor.
func takeActor(field *string, actor string) error {
	if *field == "" {
		*field = actor
		return nil
	}
	if *field != actor {
		return fmt.Errorf("%w: the command is sent by %q and names %q", work.ErrForbidden, actor, *field)
	}
	return nil
}
