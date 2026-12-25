package workapi

import (
	"context"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

func (s *Server) localPlan(ctx context.Context, req workv1.Request) workv1.Response {
	var p workv1.LocalPlanPayload
	if decodeStrict(req.Payload, &p) != nil {
		return failed(workv1.CodeInvalidRequest, "a local plan needs one action and its fields")
	}
	digest, ok := agentPostingDigest(p.Secret)
	if !ok {
		return unauthorizedAgentPost()
	}
	p.Secret = ""
	out, err := s.deps.LocalPlans.Handle(ctx, workstate.LocalPlanActor{
		WorkID: req.WorkID, ParticipantID: req.Actor, Digest: digest,
	}, req.CommandID, p)
	if err != nil {
		return agentPostReply(workruntime.CommandResult{}, err)
	}
	answer := workv1.LocalPlanResult{Plans: make([]workv1.LocalPlanView, 0, len(out.Plans)), CommandID: out.CommandID, Replayed: out.Replayed}
	for _, plan := range out.Plans {
		view := workv1.LocalPlanView{
			ID: plan.ID, Kind: plan.Kind, Text: plan.Text, Status: plan.Status, Version: plan.Version, RunCount: plan.RunCount,
			EventKey: plan.EventKey, IntervalMinutes: plan.IntervalMinutes, LastItemID: plan.LastItemID,
		}
		if plan.FirstAtMs != 0 {
			view.FirstAt = time.UnixMilli(plan.FirstAtMs).UTC().Format(time.RFC3339Nano)
		}
		if plan.NextAtMs != 0 {
			view.NextAt = time.UnixMilli(plan.NextAtMs).UTC().Format(time.RFC3339Nano)
		}
		answer.Plans = append(answer.Plans, view)
	}
	return workv1.Response{V: workv1.Version, LocalPlans: &answer}
}

func (s *Server) localPlanEvent(ctx context.Context, req workv1.Request) workv1.Response {
	var p workv1.LocalPlanEventPayload
	if req.CommandID != "" || decodeStrict(req.Payload, &p) != nil {
		return failed(workv1.CodeInvalidRequest, "a local plan event needs an id and event key")
	}
	return agentPostReply(workruntime.CommandResult{}, s.deps.LocalPlans.Emit(ctx, req.WorkID, req.Actor, p.Key, p.EventID))
}
