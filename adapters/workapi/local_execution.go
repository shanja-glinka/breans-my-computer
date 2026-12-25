package workapi

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

func (s *Server) localReady(ctx context.Context, req workv1.Request) workv1.Response {
	var p workv1.AgentCoordinationPayload
	if req.CommandID != "" || decodeStrict(req.Payload, &p) != nil || p.After < 0 || p.Limit < 0 || p.Limit > workv1.MaxAgentReadyPage {
		return failed(workv1.CodeInvalidRequest, "a ready read accepts an optional cursor and bounded page size")
	}
	digest, ok := agentPostingDigest(p.Secret)
	if !ok {
		return unauthorizedAgentPost()
	}
	if p.Limit == 0 {
		p.Limit = workv1.MaxAgentReadyPage
	}
	rows, err := s.deps.AgentPosts.ReadReady(ctx, req.WorkID, req.Actor, digest, p.After, p.Limit+1)
	if err != nil {
		return agentPostReply(workruntime.CommandResult{}, err)
	}
	size := min(len(rows), p.Limit)
	page := workv1.AgentReadyPage{Items: make([]workv1.AgentReadyItem, 0, size), NextAfter: p.After, HasMore: len(rows) > size}
	for _, item := range rows[:size] {
		page.Items = append(page.Items, workv1.AgentReadyItem{
			ID: item.ID, Role: item.Role, Revision: item.Revision, AcceptedSeq: item.AcceptedSeq, Review: item.ReviewOf != "",
		})
		page.NextAfter = item.AcceptedSeq
	}
	return workv1.Response{V: workv1.Version, AgentReady: &page}
}

func (s *Server) executeLocal(ctx context.Context, req workv1.Request) workv1.Response {
	action := workruntime.LocalExecutionRequest{WorkID: req.WorkID, ParticipantID: req.Actor, CommandID: req.CommandID, Op: req.Op}
	var secret string
	switch req.Op {
	case workv1.OpAgentClaim:
		var p workv1.AgentClaimPayload
		if decodeStrict(req.Payload, &p) != nil || checkID(p.ItemID) != nil {
			return failed(workv1.CodeInvalidRequest, "a claim names one eligible task and its revision")
		}
		secret = p.Secret
		action.ItemID, action.ExpectedRevision = p.ItemID, p.ExpectedRevision
	case workv1.OpAgentSubmit:
		var p workv1.AgentSubmitPayload
		if decodeStrict(req.Payload, &p) != nil || checkID(p.ExecutionRequestID) != nil || checkBody(p.Text) != nil || !validEvidence(p.Evidence) {
			return failed(workv1.CodeInvalidRequest, "a local result needs a claim id, text and optional evidence")
		}
		secret = p.Secret
		action.ExecutionRequestID, action.Text, action.Evidence = p.ExecutionRequestID, p.Text, p.Evidence
	case workv1.OpAgentReview:
		var p workv1.AgentReviewPayload
		if decodeStrict(req.Payload, &p) != nil || checkIDs(p.ExecutionRequestID, p.Verdict) != nil || checkBody(p.Remarks) != nil {
			return failed(workv1.CodeInvalidRequest, "a review needs a claim id, verdict and optional remarks")
		}
		secret = p.Secret
		action.ExecutionRequestID, action.Verdict, action.Remarks = p.ExecutionRequestID, p.Verdict, p.Remarks
	case workv1.OpAgentEnd:
		var p workv1.AgentEndPayload
		if decodeStrict(req.Payload, &p) != nil || checkID(p.ExecutionRequestID) != nil || checkReason(p.Reason) != nil {
			return failed(workv1.CodeInvalidRequest, "a local outcome needs a claim id, state and optional reason")
		}
		secret = p.Secret
		action.ExecutionRequestID, action.Outcome, action.Reason = p.ExecutionRequestID, p.Outcome, p.Reason
	}
	digest, ok := agentPostingDigest(secret)
	if !ok {
		return unauthorizedAgentPost()
	}
	action.Credential = digest
	res, err := s.deps.AgentPosts.ExecuteLocal(ctx, action)
	reply := agentPostReply(workruntime.CommandResult{Receipt: res.Receipt}, err)
	if view := res.Claim; view != nil && err == nil {
		reply.AgentClaim = &workv1.AgentClaim{
			ItemID: view.Item.ID, Status: workv1.AgentClaimAcquired, Review: view.Item.ReviewOf != "", ExecutionRequestID: view.Attempt.ExecutionRequestID, AttemptID: view.Attempt.ID,
			Generation: view.Attempt.Generation, State: string(view.Item.State), Outcome: string(view.Attempt.Outcome), Current: view.Current,
		}
		if view.Current {
			reply.AgentClaim.Goal, reply.AgentClaim.Context, reply.AgentClaim.Role = view.Item.Goal, view.Attempt.Snapshot.Context, view.Attempt.Snapshot.Role
		}
	} else if err == nil && req.Op == workv1.OpAgentClaim {
		reply.AgentClaim = &workv1.AgentClaim{ItemID: action.ItemID, Status: workv1.AgentClaimNotAcquired, Retryable: true}
	}
	return reply
}

func validEvidence(evidence []string) bool {
	for _, line := range evidence {
		if checkBody(line) != nil {
			return false
		}
	}
	return true
}
