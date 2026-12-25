package workapi

import (
	"context"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

func (s *Server) createLocalResource(ctx context.Context, req workv1.Request) workv1.Response {
	action := workruntime.AgentFactoryRequest{WorkID: req.WorkID, CommandID: req.CommandID, ParticipantID: req.Actor}
	var secret string
	switch req.Op {
	case workv1.OpAgentCreateLocal:
		var p workv1.AgentCreateLocalPayload
		if decodeStrict(req.Payload, &p) != nil || checkID(p.Name) != nil || checkBody(p.Instructions) != nil {
			return failed(workv1.CodeInvalidRequest, "a local agent needs a name and optional instructions")
		}
		secret = p.Secret
		action.Kind, action.Name, action.Instructions = workstate.FactoryAgent, p.Name, p.Instructions
	case workv1.OpAgentCreateWork:
		var p workv1.AgentCreateWorkPayload
		if decodeStrict(req.Payload, &p) != nil || checkID(p.Representative) != nil || checkIDs(p.AgentIDs...) != nil {
			return failed(workv1.CodeInvalidRequest, "a local Work names the local agent definitions in its team and its representative")
		}
		secret = p.Secret
		action.Kind, action.AgentIDs, action.Representative = workstate.FactoryWork, p.AgentIDs, p.Representative
	case workv1.OpAgentInvite:
		var p workv1.AgentInvitePayload
		if decodeStrict(req.Payload, &p) != nil || checkIDs(p.WorkID, p.AgentID, p.ExpectedRevision) != nil {
			return failed(workv1.CodeInvalidRequest, "a local invitation names the target Work, its configuration revision and the agent definition")
		}
		secret = p.Secret
		action.Kind, action.TargetWork, action.TargetAgent, action.TargetRevision = workstate.FactoryInvite, p.WorkID, p.AgentID, p.ExpectedRevision
	}
	digest, ok := agentPostingDigest(secret)
	if !ok {
		return unauthorizedAgentPost()
	}
	action.Credential = digest
	receipt, err := s.deps.AgentPosts.CreateLocal(ctx, action)
	switch {
	case errors.Is(err, workstate.ErrAgentPostUnauthorized):
		return unauthorizedAgentPost()
	case err != nil:
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	default:
		return workv1.Response{V: workv1.Version, AgentCreation: &workv1.AgentCreation{ID: receipt.ID, ConfigRevision: receipt.ConfigRevision, Replayed: receipt.Replayed}}
	}
}

func (s *Server) ownLocalAgentProfile(ctx context.Context, req workv1.Request) workv1.Response {
	var p workv1.AgentOwnProfilePayload
	if req.CommandID != "" || decodeStrict(req.Payload, &p) != nil {
		return failed(workv1.CodeInvalidRequest, "an own profile read takes no selectors")
	}
	digest, ok := agentPostingDigest(p.Secret)
	if !ok {
		return unauthorizedAgentPost()
	}
	profile, err := s.deps.AgentPosts.ReadOwnProfile(ctx, req.WorkID, req.Actor, digest)
	if errors.Is(err, workstate.ErrAgentPostUnauthorized) {
		return unauthorizedAgentPost()
	}
	if err != nil {
		return workv1.Response{V: workv1.Version, Error: failure(err)}
	}
	return workv1.Response{V: workv1.Version, AgentOwnProfile: &workv1.AgentOwnProfile{
		AgentID: profile.AgentID, Name: profile.Name, Instructions: profile.Instructions,
	}}
}
