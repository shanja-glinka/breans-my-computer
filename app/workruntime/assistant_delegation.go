package workruntime

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// AssistantFinalJournal serializes an assistant action with input reservations and publication staging.
type AssistantFinalJournal interface {
	CommitAssistantFinal(context.Context, workconvv1.ActRequest, *workconvv1.Candidate, workstate.Transition) (workconvv1.ActReceipt, error)
}

// AssistantDelegation applies an explicit representative handoff to the Work cooperator.
type AssistantDelegation struct {
	journal AssistantFinalJournal
	clock   ports.Clock
}

// NewAssistantDelegation connects the explicit handoff to the Work journal.
func NewAssistantDelegation(journal AssistantFinalJournal, clock ports.Clock) *AssistantDelegation {
	return &AssistantDelegation{journal: journal, clock: clock}
}

// Execute delegates one child from the real running Item after the input-set fence succeeds.
func (uc *AssistantDelegation) Execute(ctx context.Context, req workconvv1.ActRequest) (workconvv1.ActReceipt, error) {
	var args struct {
		Goal string `json:"goal"`
	}
	if req.Tool != "delegate" || req.ContextClass != workleasev1.OwnerDialogue ||
		decodeSiteArgs(req.Arguments, &args) != nil || checkSiteText("goal", args.Goal, true) != nil {
		return workconvv1.ActReceipt{}, workleasev1.ErrInvalid
	}
	digest, err := workleasev1.DigestOf(req.InputSet.ActionKey)
	if err != nil {
		return workconvv1.ActReceipt{}, err
	}
	ref := "assistant-delegate:" + digest
	transition := func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		cooperator := st.Work.LocalCooperatorID
		if st.Work.Coop {
			for _, participant := range st.Work.Participants {
				if participant.Kind == work.ParticipantCooperator {
					cooperator = participant.ID
					break
				}
			}
		}
		if cooperator == "" || cooperator == st.Work.RepresentativeID {
			return st, nil, nil, work.ErrForbidden
		}
		return st.Delegate(work.DelegateInput{
			CommandRef: ref, Origin: threadcore.OriginAgent, ExecutionRequestID: req.InputSet.ActionKey.ExecutionRequestID,
			ChildItemID: workids.ItemID(ref), TargetID: cooperator, Goal: args.Goal,
		})
	}
	return uc.journal.CommitAssistantFinal(ctx, req, nil,
		settled(settleEnv{ref: ref, origin: threadcore.OriginAgent, nowMs: nowMs(uc.clock)}, transition))
}
