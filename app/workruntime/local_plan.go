package workruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/domain/agentplan"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// LocalPlans accepts grants for self-scheduling through the local Work runtime.
type LocalPlans struct {
	store workstate.LocalPlanStore
}

// NewLocalPlans wires persistent scheduling for local Work participants.
func NewLocalPlans(store workstate.LocalPlanStore) *LocalPlans {
	return &LocalPlans{store: store}
}

// Handle reads or changes a plan owned by the authenticated participant.
func (uc *LocalPlans) Handle(ctx context.Context, actor workstate.LocalPlanActor, commandID string, req workv1.LocalPlanPayload) (workstate.LocalPlanAnswer, error) {
	if invalidPostingActor(actor.ParticipantID) || actor.WorkID == "" {
		return workstate.LocalPlanAnswer{}, workstate.ErrAgentPostUnauthorized
	}
	plan, err := planFromPayload(req, commandID)
	if err != nil {
		return workstate.LocalPlanAnswer{}, err
	}
	if req.Action == "list" || req.Action == "get" {
		list, err := uc.store.ReadLocalPlans(ctx, actor, plan.ID)
		return workstate.LocalPlanAnswer{Plans: list}, err
	}
	return uc.store.ChangeLocalPlan(ctx, actor, workstate.LocalPlanChange{Action: req.Action, CommandID: commandID, Plan: plan})
}

func planFromPayload(req workv1.LocalPlanPayload, commandID string) (workstate.LocalPlan, error) {
	read := req.Action == "list" || req.Action == "get"
	creating := req.Action == "create"
	updating := req.Action == "update"
	if (commandID == "") != read || (req.PlanID == "") != (req.Action == "list") || !validLocalPlanKey(req.PlanID, req.Action == "list") {
		return workstate.LocalPlan{}, work.ErrInvalid
	}
	plan := workstate.LocalPlan{ID: req.PlanID, Version: req.ExpectedVersion}
	if !creating && !updating {
		if req.Kind != "" || req.Text != "" || req.RunAt != "" || req.IntervalMinutes != 0 || req.EventKey != "" {
			return workstate.LocalPlan{}, work.ErrInvalid
		}
		switch req.Action {
		case "list", "get":
			if plan.Version == 0 {
				return plan, nil
			}
		case "pause", "resume", "stop":
			if plan.Version > 0 {
				return plan, nil
			}
		}
		return workstate.LocalPlan{}, work.ErrInvalid
	}
	if creating && plan.Version != 0 || updating && plan.Version <= 0 || strings.TrimSpace(req.Text) == "" || !utf8.ValidString(req.Text) || len(req.Text) > workstate.TimerTextMaxBytes {
		return workstate.LocalPlan{}, work.ErrInvalid
	}
	plan.Kind, plan.Text, plan.IntervalMinutes, plan.EventKey = req.Kind, req.Text, req.IntervalMinutes, req.EventKey
	firstAt, ok := agentplan.Parse(plan.Kind, req.RunAt, plan.EventKey, plan.IntervalMinutes, workv1.MaxIDBytes)
	if !ok {
		return workstate.LocalPlan{}, work.ErrInvalid
	}
	plan.FirstAtMs, plan.NextAtMs = firstAt, firstAt
	return plan, nil
}

func validLocalPlanKey(key string, allowEmpty bool) bool {
	return agentplan.ValidKey(key, workv1.MaxIDBytes, allowEmpty)
}

// Emit records a named event on behalf of the local Work owner.
func (uc *LocalPlans) Emit(ctx context.Context, workID, ownerID, key, eventID string) error {
	if workID == "" || ownerID == "" || !validLocalPlanKey(key, false) || !validLocalPlanKey(eventID, false) {
		return work.ErrInvalid
	}
	return uc.store.EmitLocalPlanEvent(ctx, workID, ownerID, key, eventID)
}

// Dispatch applies a bounded batch of due plans as system-origin tasks for their respective agents.
func (uc *LocalPlans) Dispatch(ctx context.Context) error {
	return uc.store.DispatchLocalPlans(ctx, localPlanExecution)
}

func localPlanExecution(workID, participantID string, plan workstate.LocalPlan) (workstate.LocalPlanExecution, error) {
	key, err := json.Marshal([]any{participantID, plan.ID, plan.RunCount + 1})
	if err != nil {
		return workstate.LocalPlanExecution{}, err
	}
	sum := sha256.Sum256(key)
	commandID := "local-plan:" + hex.EncodeToString(sum[:])
	in := work.AcceptMessageInput{
		CommandRef: commandID, Origin: threadcore.OriginSystem, AuthorID: DutyAuthorID, AddressedTo: participantID,
		ItemID: workids.ItemID(commandID), MessageID: workids.MessageID(commandID), Text: plan.Text,
	}
	if err := checkIDs(workID, commandID); err != nil {
		return workstate.LocalPlanExecution{}, err
	}
	p, err := bind("LocalAgentPlan", in, in.ItemID, func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		if !s.Work.LocalOnly {
			return s, nil, nil, fmt.Errorf("%w: an agent plan uses a local Work", work.ErrForbidden)
		}
		if _, err := s.AgentPostParticipant(participantID); err != nil {
			return s, nil, nil, err
		}
		return s.AcceptMessage(in)
	})
	if err != nil {
		return workstate.LocalPlanExecution{}, err
	}
	return workstate.LocalPlanExecution{
		CommandID: commandID, ItemID: in.ItemID, Fingerprint: p.fingerprint,
		Apply: settled(settleEnv{ref: commandID, origin: threadcore.OriginSystem}, p.transition),
	}, nil
}
