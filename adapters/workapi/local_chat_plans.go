package workapi

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localchatv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	chatapp "github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/localchat"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/localchat"
)

func (s *Server) localChatPlan(ctx context.Context, req workv1.Request) workv1.Response {
	if req.Op == localchatv1.OpPlanEvent {
		var p localchatv1.PlanEventPayload
		if req.CommandID != "" || decodeStrict(req.Payload, &p) != nil || checkIDs(p.EventID, p.EventKey) != nil {
			return failed(workv1.CodeInvalidRequest, localchat.ErrInvalid.Error())
		}
		err := s.deps.LocalChat.Signal(ctx, req.ChatID, req.Actor, p.EventKey, p.EventID)
		return localChatReply(&localchatv1.Answer{Recorded: true}, err)
	}
	var p localchatv1.PlanPayload
	if decodeStrict(req.Payload, &p) != nil || checkIDs(p.PlanID, p.Kind, p.EventKey, p.ReplyToAgent, p.RunAt) != nil {
		return failed(workv1.CodeInvalidRequest, localchat.ErrInvalid.Error())
	}
	digest, ok := agentPostingDigest(p.Secret)
	if !ok {
		return localChatReply(nil, localchat.ErrUnauthorized)
	}
	plan := localchat.Plan{
		ID: p.PlanID, Kind: p.Kind, Text: p.Text, EventKey: p.EventKey, ReplyTo: p.ReplyToAgent,
		IntervalMinutes: p.IntervalMinutes, Version: p.ExpectedVersion,
	}
	out, err := s.deps.LocalChat.Plan(ctx, localchat.Principal{ChatID: req.ChatID, AgentID: req.Actor, Digest: digest},
		req.CommandID, chatapp.PlanRequest{Action: p.Action, RunAt: p.RunAt, Plan: plan})
	if err != nil {
		return localChatReply(nil, err)
	}
	answer := localchatv1.Plans{Plans: make([]localchatv1.Plan, 0, len(out.Plans)), Replayed: out.Replayed}
	for _, v := range out.Plans {
		answer.Plans = append(answer.Plans, localchatv1.Plan{
			ID: v.ID, Kind: v.Kind, Text: v.Text, ReplyToAgent: v.ReplyTo, EventKey: v.EventKey, FirstAtMS: v.FirstAtMS, NextAtMS: v.NextAtMS,
			IntervalMinutes: v.IntervalMinutes, Status: v.Status, Version: v.Version, RunCount: v.RunCount, LastTurnID: v.LastTurnID,
		})
	}
	return localChatReply(&localchatv1.Answer{Plans: &answer}, nil)
}
