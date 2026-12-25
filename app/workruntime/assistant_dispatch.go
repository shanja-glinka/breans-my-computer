package workruntime

import (
	"context"
	"errors"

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
	journal AssistantExecutionJournal
	broker  AssistantBroker
	team    TeamStore
}

// NewAssistantDispatch wires the reserved Start journal to the protected broker lane.
func NewAssistantDispatch(journal AssistantExecutionJournal, broker AssistantBroker) *AssistantDispatch {
	return &AssistantDispatch{journal: journal, broker: broker}
}

// Reserve writes the managed Work attempt and the matching Start outbox together.
// req comes from the authenticated route selector and carries its reserved execution key.
func (uc *AssistantDispatch) Reserve(ctx context.Context, req workleasev1.StartRequest, now int64) error {
	team := teamFacts(ctx, uc.team, req.Scope.WorkID)
	return uc.journal.ReserveAssistantStart(ctx, req, func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		next, events, out, err := st.ScheduleAssistantItem(work.ScheduleInput{
			CommandRef: "assistant-start:" + req.ExecutionRequestID, Origin: threadcore.OriginSystem,
			ParticipantID: req.Participant.ParticipantID, NowMs: now, Team: team,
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
