package workruntime

import (
	"context"
	"errors"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// AssistantExecutionJournal stores Start before I/O and records only verified broker replies.
type AssistantExecutionJournal interface {
	ReserveAssistantStart(context.Context, workleasev1.StartRequest, workstate.Transition) error
	ReadAssistantStart(context.Context, string) (workleasev1.StartRequest, int64, bool, error)
	ObserveAssistantState(context.Context, workleasev1.Attempt, workleasev1.LocalState, string) error
}

// AssistantBrokerState carries a LocalState with the provider turn ID attested by its transport.
type AssistantBrokerState struct {
	State        workleasev1.LocalState
	NativeTurnID string
}

// AssistantBroker is the authenticated local lane, independent of Bridge polling.
type AssistantBroker interface {
	Start(context.Context, workleasev1.StartRequest) (AssistantBrokerState, error)
	Status(context.Context, workleasev1.StatusRequest) (AssistantBrokerState, error)
	WaitChanges(context.Context, workleasev1.WaitChangesRequest) (AssistantBrokerState, error)
}

// AssistantDispatch drains the local Start outbox and reconciles the original attempt.
type AssistantDispatch struct {
	audience ExchangeAudience
	journal  AssistantExecutionJournal
	broker   AssistantBroker
	team     TeamStore
	stack    StackReader
	runs     ProjectRuns
	notes    *Interrupted
	state    assistantInterruptionJournal
}

// assistantInterruptionJournal reads the prior attempts and the tool calls recorded by the local Work journal.
type assistantInterruptionJournal interface {
	Load(context.Context, string) (work.State, error)
	folderReader
	workstate.RoleToolStore
}

// NewAssistantDispatch wires the reserved Start journal to the protected broker lane.
func NewAssistantDispatch(journal AssistantExecutionJournal, broker AssistantBroker) *AssistantDispatch {
	uc := &AssistantDispatch{journal: journal, broker: broker}
	if state, ok := journal.(assistantInterruptionJournal); ok {
		uc.state = state
		uc.notes = NewInterrupted(nil, NewAttemptFacts(state, state, nil, nil), nil)
	}
	return uc
}

// Reserve writes the managed Work attempt and the matching Start outbox together.
// req comes from the authenticated route selector and carries its reserved execution key.
func (uc *AssistantDispatch) Reserve(ctx context.Context, req workleasev1.StartRequest, now int64) error {
	team := teamFacts(ctx, uc.team, uc.stack, uc.runs, req.Scope.WorkID)
	note, err := uc.interruptionNote(ctx, &req, now)
	if err != nil {
		return err
	}
	var facts projectFacts
	ctx = projectRead(ctx, uc.journal, uc.audience, req.Scope.WorkID, now, &facts)
	return uc.journal.ReserveAssistantStart(ctx, req, func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		var notes []work.InterruptedNote
		if uc.notes != nil && req.Payload != nil {
			previous := previousInterruptedAttempt(st, req.ItemID)
			if note.ExecutionRequestID != previous.ExecutionRequestID {
				return st, nil, nil, workstate.ErrNotAccepted
			}
			if note.ExecutionRequestID != "" {
				notes = append(notes, note)
			}
		}
		next, events, out, err := st.ScheduleAssistantItem(work.ScheduleInput{
			CommandRef: "assistant-start:" + req.ExecutionRequestID, Origin: threadcore.OriginSystem, Interrupted: notes,
			ParticipantID: req.Participant.ParticipantID, NowMs: now, Team: team, ProjectConditions: facts.memory.Conditions,
			Attempts: []work.AttemptSlot{{AttemptID: req.TurnID, ExecutionRequestID: req.ExecutionRequestID}},
		}, req.ItemID)
		if err != nil {
			return st, nil, nil, err
		}
		if len(out) != 1 || out[0].Kind != work.OutgoingExecute || out[0].ExecutionRequestID != req.ExecutionRequestID {
			return st, nil, nil, workstate.ErrNotAccepted
		}
		// Its only execution request is the local Start outbox, committed by the journal.
		return next, events, nil, nil
	})
}

// interruptionNote freezes the computer's note as input context before the local Start is journaled.
func (uc *AssistantDispatch) interruptionNote(ctx context.Context, req *workleasev1.StartRequest, now int64) (work.InterruptedNote, error) {
	if uc.notes == nil || req.Payload == nil {
		return work.InterruptedNote{}, nil
	}
	if err := req.Validate(); err != nil {
		return work.InterruptedNote{}, err
	}
	st, err := uc.state.Load(ctx, req.Scope.WorkID)
	if err != nil {
		return work.InterruptedNote{}, err
	}
	for _, att := range st.Attempts {
		if att.ExecutionRequestID == req.ExecutionRequestID {
			return work.InterruptedNote{}, uc.reuseInterruptedStart(ctx, req)
		}
	}
	previous := previousInterruptedAttempt(st, req.ItemID)
	if previous.ExecutionRequestID == "" {
		return work.InterruptedNote{}, nil
	}
	note := work.InterruptedNote{
		ExecutionRequestID: previous.ExecutionRequestID,
		Text:               uc.notes.note(ctx, st, previous, now),
	}
	local := note.Text
	if action, finding, ok := st.ExternalFinding(previous.ExecutionRequestID); ok {
		switch finding {
		case work.FindingHappened:
			local = "The owner confirmed that the external action is done: " + string(action) + ". Do not repeat it.\n\n" + local
		case work.FindingNotHappened:
			local = "The owner confirmed that the external action did not happen: " + string(action) + ".\n\n" + local
		}
	}
	return note, bindAssistantContext(req, req.Payload.Context+assistantInterruptionHeading+local)
}

// assistantInterruptionHeading introduces the computer's note after any context already supplied by the caller.
const assistantInterruptionHeading = "\n\nComputer's note about your previous attempt\n"

// reuseInterruptedStart keeps a reservation's exact note when the caller retries its original request.
func (uc *AssistantDispatch) reuseInterruptedStart(ctx context.Context, req *workleasev1.StartRequest) error {
	stored, _, _, err := uc.journal.ReadAssistantStart(ctx, req.ExecutionRequestID)
	if err != nil || stored.Payload == nil || stored.RequestDigest == req.RequestDigest {
		return err
	}
	section := strings.LastIndex(stored.Payload.Context, assistantInterruptionHeading)
	if section < 0 || stored.Payload.Context[:section] != req.Payload.Context {
		return nil
	}
	return bindAssistantContext(req, stored.Payload.Context)
}

// bindAssistantContext binds the new context under the same local input and Start digest checks as the original.
func bindAssistantContext(req *workleasev1.StartRequest, text string) error {
	payload := *req.Payload
	payload.Context = text
	if len(payload.Text)+len(payload.Context) > workleasev1.MaxTextBytes {
		return ErrAssistantNoRoute
	}
	digest, err := payload.InputDigest()
	if err != nil {
		return err
	}
	payload.Digest = digest
	req.Payload = &payload
	req.RequestDigest, err = req.StartDigest()
	return err
}

type assistantRouteLookup interface {
	LocalAssistantAttempt(context.Context, string, string) (bool, error)
}

func isLocalAssistantAttempt(ctx context.Context, store workstate.Store, workID, id string) (bool, error) {
	if owner, ok := store.(assistantRouteLookup); ok {
		return owner.LocalAssistantAttempt(ctx, workID, id)
	}
	return false, nil
}

// ErrAssistantLocalResult reports a Bridge result for a protected local execution.
var ErrAssistantLocalResult = errors.New("local Work attempt requires a typed broker result")

// Deliver starts a durable offer once per key and otherwise reconciles through Status.
func (uc *AssistantDispatch) Deliver(ctx context.Context, executionID string) error {
	req, _, pending, err := uc.journal.ReadAssistantStart(ctx, executionID)
	if err != nil {
		return err
	}
	status := assistantStatus(req)
	var observation AssistantBrokerState
	if pending {
		// The I/O boundary authorizes the offer only in the version the broker negotiated for the lane (A §4.2).
		if err := req.ValidateForLocalVersion(workleasev1.LocalInputVersion); err != nil {
			return err
		}
		observation, err = uc.broker.Start(ctx, req)
	} else {
		observation, err = uc.broker.Status(ctx, status)
	}
	if err != nil {
		return err
	}
	if !observation.State.MatchesStatus(status) {
		return workleasev1.ErrInvalid
	}
	nativeTurnID, err := attestedNativeTurnID(observation)
	if err != nil {
		return err
	}
	return uc.journal.ObserveAssistantState(ctx, req.Attempt, observation.State, nativeTurnID)
}

// Wait watches one original attempt without holding the journal transaction over the broker call.
func (uc *AssistantDispatch) Wait(ctx context.Context, executionID string, waitMS int64) error {
	req, version, pending, err := uc.journal.ReadAssistantStart(ctx, executionID)
	if err != nil {
		return err
	}
	if pending || version == 0 {
		return workstate.ErrNotAccepted
	}
	wait := workleasev1.WaitChangesRequest{StatusRequest: assistantStatus(req), AfterVersion: version, WaitMS: waitMS}
	if err := wait.Validate(); err != nil {
		return err
	}
	observation, err := uc.broker.WaitChanges(ctx, wait)
	if err != nil {
		return err
	}
	if !observation.State.MatchesWait(wait) {
		return workleasev1.ErrInvalid
	}
	nativeTurnID, err := attestedNativeTurnID(observation)
	if err != nil {
		return err
	}
	return uc.journal.ObserveAssistantState(ctx, req.Attempt, observation.State, nativeTurnID)
}

// assistantStatus pins a status or wait request to the attempt and the version of its offer, so a reply of another version never matches.
func assistantStatus(req workleasev1.StartRequest) workleasev1.StatusRequest {
	return workleasev1.StatusRequest{Header: wire.V1(), Attempt: req.Attempt, LocalVersion: req.LocalVersion}
}

// attestedNativeTurnID returns the provider turn the broker confirmed. A running v2 state carries it (A §4.2 №7); a transport
// value may repeat that turn but never name another one.
func attestedNativeTurnID(o AssistantBrokerState) (string, error) {
	turn := o.NativeTurnID
	if confirmed := o.State.NativeTurnID; confirmed != "" {
		if turn != "" && turn != confirmed {
			return "", workleasev1.ErrInvalid
		}
		turn = confirmed
	}
	return turn, nil
}

// WithProjectAudience gives local scheduling the current audience of the Work.
func (uc *AssistantDispatch) WithProjectAudience(a ExchangeAudience) *AssistantDispatch {
	uc.audience = a
	return uc
}
