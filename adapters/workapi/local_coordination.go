package workapi

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

func (s *Server) agentCoordination(ctx context.Context, req workv1.Request) workv1.Response {
	var p workv1.AgentCoordinationPayload
	if req.CommandID != "" || decodeStrict(req.Payload, &p) != nil || p.After < 0 || p.Limit < 0 || p.Limit > workv1.MaxCoordinationPage {
		return failed(workv1.CodeInvalidRequest, "a coordination read accepts an optional cursor and bounded page size")
	}
	digest, ok := agentPostingDigest(p.Secret)
	if !ok {
		return unauthorizedAgentPost()
	}
	if p.Limit == 0 {
		p.Limit = workv1.MaxCoordinationPage
	}
	rows, err := s.deps.AgentPosts.ReadCoordination(ctx, req.WorkID, req.Actor, digest, p.After, p.Limit+1)
	if err != nil {
		return agentPostReply(workruntime.CommandResult{}, err)
	}
	size := min(len(rows), p.Limit)
	page := workv1.AgentCoordinationPage{Items: make([]workv1.AgentCoordinationItem, 0, size), NextAfter: p.After, HasMore: len(rows) > size}
	for _, row := range rows[:size] {
		it := row.Item
		page.Items = append(page.Items, workv1.AgentCoordinationItem{
			ID: it.ID, ParentID: it.ParentID, AssigneeID: it.AssigneeID, Role: it.Role, State: string(it.State), Goal: it.Goal,
			Revision: it.Revision, AcceptedSeq: it.AcceptedSeq, Assign: row.Assign, Delegate: row.Delegate,
		})
		page.NextAfter = it.AcceptedSeq
	}
	return workv1.Response{V: workv1.Version, AgentCoordination: &page}
}

func (s *Server) coordinateLocalWork(ctx context.Context, req workv1.Request) workv1.Response {
	action := workruntime.AgentCoordinationRequest{WorkID: req.WorkID, CommandID: req.CommandID, ParticipantID: req.Actor}
	var secret string
	switch req.Op {
	case workv1.OpAgentAssign:
		var p workv1.AgentAssignPayload
		if decodeStrict(req.Payload, &p) != nil || checkIDs(p.ItemID, p.AssigneeID) != nil {
			return failed(workv1.CodeInvalidRequest, "assignment names the task revision and the agent taking it")
		}
		secret = p.Secret
		action.ItemID, action.TargetID, action.ExpectedRevision = p.ItemID, p.AssigneeID, p.ExpectedRevision
	case workv1.OpAgentDelegate:
		var p workv1.AgentDelegatePayload
		if decodeStrict(req.Payload, &p) != nil || checkIDs(p.ParentID, p.TargetID, p.Role) != nil || checkBody(p.Goal) != nil {
			return failed(workv1.CodeInvalidRequest, "delegation names the parent revision, goal and the agent taking the part")
		}
		secret = p.Secret
		action.ItemID, action.TargetID, action.ExpectedRevision = p.ParentID, p.TargetID, p.ExpectedRevision
		action.Delegate, action.Goal, action.Role = true, p.Goal, p.Role
	}
	digest, ok := agentPostingDigest(secret)
	if !ok {
		return unauthorizedAgentPost()
	}
	action.Credential = digest
	res, err := s.deps.AgentPosts.Coordinate(ctx, action)
	return agentPostReply(res, err)
}
