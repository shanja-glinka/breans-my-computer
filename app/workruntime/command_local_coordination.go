package workruntime

import (
	"context"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// ReadCoordination retrieves a scoped page of the selected cooperator's tasks.
func (uc *AgentPost) ReadCoordination(ctx context.Context, workID, participantID string, digest [32]byte, after int64, limit int) ([]work.LocalCoordinationItem, error) {
	if workID == "" || invalidPostingActor(participantID) || after < 0 || limit < 1 || limit > workv1.MaxCoordinationPage+1 {
		return nil, fmt.Errorf("%w: a coordination read needs a work, an agent, a nonnegative cursor and a bounded limit", work.ErrInvalid)
	}
	return uc.store.ReadLocalCoordination(ctx, workID, participantID, digest, after, limit)
}

// AgentCoordinationRequest applies one revision-checked local cooperator action.
type AgentCoordinationRequest struct {
	WorkID           string
	CommandID        string
	ParticipantID    string
	Credential       [32]byte
	ItemID           string
	TargetID         string
	ExpectedRevision int64
	Delegate         bool
	Goal             string
	Role             string
}

// Coordinate applies an authorized local assignment or delegation. The grant
// check, command replay and Work transition share a transaction.
func (uc *AgentPost) Coordinate(ctx context.Context, req AgentCoordinationRequest) (CommandResult, error) {
	if req.WorkID == "" || req.CommandID == "" || invalidPostingActor(req.ParticipantID) ||
		req.ItemID == "" || req.TargetID == "" || req.ExpectedRevision < 1 {
		return CommandResult{}, fmt.Errorf("%w: a coordination action needs its work, item revision, target and actor", work.ErrInvalid)
	}
	receipt, state, err := uc.store.ApplyAgentPost(ctx, req.WorkID, req.ParticipantID, req.Credential, func(grant workstate.AgentPostGrant) (string, string, workstate.Transition, error) {
		if !grant.Coordinate {
			return "", "", nil, workstate.ErrAgentPostUnauthorized
		}
		ref := postingID("local-coord-", grant.ParticipantID, grant.AgentID, req.CommandID)
		fingerprint, action, err := prepareLocalCoordination(ref, grant.ParticipantID, req)
		return ref, fingerprint, action, err
	})
	if receipt.CommandID != "" {
		receipt.CommandID = req.CommandID
	}
	return CommandResult{Receipt: receipt, State: state}, err
}

func prepareLocalCoordination(ref, actor string, req AgentCoordinationRequest) (string, workstate.Transition, error) {
	if req.Delegate {
		action := work.LocalDelegationInput{
			CommandRef: ref, ActorID: actor, ParentID: req.ItemID, ExpectedRevision: req.ExpectedRevision,
			Part: work.DelegatePart{ChildItemID: postingID("local-part-", ref, req.ItemID), TargetID: req.TargetID, Goal: req.Goal, Role: req.Role},
		}
		h, err := fingerprint("DelegateLocalPart", action)
		return h, func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return st.DelegateLocal(action)
		}, err
	}
	action := work.AssignInput{
		CommandRef: ref, Origin: threadcore.OriginAgent, ItemID: req.ItemID, ActorID: actor, AssigneeID: req.TargetID,
		ExpectedRevision: req.ExpectedRevision,
	}
	h, err := fingerprint("AssignLocalPart", action)
	return h, func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		if !st.IsLocalCooperator(actor) {
			return st, nil, nil, work.ErrForbidden
		}
		return st.Assign(action)
	}, err
}
