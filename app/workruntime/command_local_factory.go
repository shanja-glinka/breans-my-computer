package workruntime

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// AgentFactoryRequest requests creation of one local resource under a scoped
// credential. An agent definition initiates no managed execution.
type AgentFactoryRequest struct {
	WorkID         string
	ParticipantID  string
	CommandID      string
	Credential     [32]byte
	Kind           workstate.LocalFactoryKind
	Name           string
	Instructions   string
	AgentIDs       []string
	Representative string
	TargetWork     string
	TargetAgent    string
	TargetRevision string
}

// CreateLocal uses the owner-issued factory scope. Calls establish reusable
// local identities and Work configuration without granting children any rights.
func (uc *AgentPost) CreateLocal(ctx context.Context, req AgentFactoryRequest) (workstate.LocalFactoryReceipt, error) {
	if req.WorkID == "" || invalidPostingActor(req.ParticipantID) || req.CommandID == "" {
		return workstate.LocalFactoryReceipt{}, fmt.Errorf("%w: a local creation needs its source Work, agent and command id", work.ErrInvalid)
	}
	fp, err := localCreationFingerprint(req)
	if err != nil {
		return workstate.LocalFactoryReceipt{}, err
	}
	return uc.store.ApplyLocalFactory(ctx, req.WorkID, req.ParticipantID, req.CommandID, req.Credential, func(grant workstate.AgentPostGrant) (workstate.LocalFactoryDraft, error) {
		id := postingID("local-"+string(req.Kind)+"-", req.WorkID, grant.OwnerID, grant.ParticipantID, grant.AgentID, req.CommandID)
		draft := workstate.LocalFactoryDraft{Kind: req.Kind, ID: id, Fingerprint: fp, Name: req.Name, Instructions: req.Instructions}
		switch req.Kind {
		case workstate.FactoryWork:
			draft.Work = localFactoryWork(id, grant.OwnerID, req.AgentIDs, req.Representative)
		case workstate.FactoryInvite:
			draft.ID = req.TargetAgent
			draft.Invite = workstate.LocalFactoryInvite{
				WorkID: req.TargetWork, ExpectedRevision: req.TargetRevision, Revision: id, Member: localFactoryMember(req.TargetAgent),
			}
		}
		return draft, nil
	})
}

func localCreationFingerprint(req AgentFactoryRequest) (string, error) {
	switch req.Kind {
	case workstate.FactoryAgent:
		if strings.TrimSpace(req.Name) == "" || len(req.Name) > workv1.MaxIDBytes || len(req.Instructions) > work.MaxTextBytes {
			return "", fmt.Errorf("%w: a local agent needs a bounded name and bounded instructions", work.ErrInvalid)
		}
		return fingerprint("CreateLocalAgent", struct{ Name, Instructions string }{req.Name, req.Instructions})
	case workstate.FactoryWork:
		if len(req.AgentIDs) == 0 || len(req.AgentIDs) > workbridgev1.MaxParticipants || !slices.Contains(req.AgentIDs, req.Representative) {
			return "", fmt.Errorf("%w: a local Work needs one to %d agents and one of them as its representative", work.ErrInvalid, workbridgev1.MaxParticipants)
		}
		for i, id := range req.AgentIDs {
			if invalidPostingActor(id) || slices.Contains(req.AgentIDs[:i], id) {
				return "", fmt.Errorf("%w: a local Work needs distinct local agent identities", work.ErrInvalid)
			}
		}
		return fingerprint("CreateLocalWork", struct {
			AgentIDs       []string
			Representative string
		}{req.AgentIDs, req.Representative})
	case workstate.FactoryInvite:
		if invalidPostingActor(req.TargetAgent) || req.TargetWork == "" || req.TargetWork == req.WorkID || req.TargetRevision == "" {
			return "", fmt.Errorf("%w: a local invitation needs another Work, its current configuration revision and an agent definition", work.ErrInvalid)
		}
		return fingerprint("InviteLocalAgent", struct {
			WorkID, AgentID, ExpectedRevision string
		}{req.TargetWork, req.TargetAgent, req.TargetRevision})
	default:
		return "", fmt.Errorf("%w: local factory action must define an agent, create a Work or add a member", work.ErrInvalid)
	}
}

func localFactoryWork(id, ownerID string, agentIDs []string, representative string) work.Work {
	cfg := work.Work{
		ID: id, OwnerID: ownerID, ConfigRevision: "v1", RepresentativeID: representative, LocalOnly: true,
		Limits: work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 1},
	}
	for _, a := range agentIDs {
		cfg.Participants = append(cfg.Participants, localFactoryMember(a))
	}
	return cfg
}

func localFactoryMember(agent string) work.Participant {
	return work.Participant{ID: agent, AgentID: agent, Roles: []string{"member"}, DefaultRole: "member"}
}

// ReadOwnProfile retrieves the authenticated local member's own factory definition.
func (uc *AgentPost) ReadOwnProfile(ctx context.Context, workID, participantID string, digest [32]byte) (workstate.LocalAgentProfile, error) {
	if workID == "" || invalidPostingActor(participantID) {
		return workstate.LocalAgentProfile{}, fmt.Errorf("%w: a local agent profile read needs a Work and an agent", work.ErrInvalid)
	}
	return uc.store.ReadOwnProfile(ctx, workID, participantID, digest)
}
