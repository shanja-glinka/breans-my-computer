package localchat

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/domain/agentplan"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/localchat"
)

// PlanRequest is the requested mutation or read of an exact scoped Chat schedule.
type PlanRequest struct {
	Action, RunAt string
	Plan          localchat.Plan
}

// Plan applies a versioned local self-schedule or reads the schedules of this agent.
func (s *Service) Plan(ctx context.Context, actor localchat.Principal, commandID string, req PlanRequest) (localchat.PlanAnswer, error) {
	p := req.Plan
	if actor.ChatID == "" || !ordinaryAgent(actor.AgentID) || !agentplan.ValidKey(p.ID, 128, req.Action == "list") {
		return localchat.PlanAnswer{}, localchat.ErrInvalid
	}
	switch req.Action {
	case "create", "update":
		if commandID == "" || (req.Action == "create" && p.Version != 0) || (req.Action == "update" && p.Version <= 0) ||
			strings.TrimSpace(p.Text) == "" || len(p.Text) > localchat.MaxTextBytes || !utf8.ValidString(p.Text) || strings.ContainsRune(p.Text, 0) ||
			(p.ReplyTo != "" && (!ordinaryAgent(p.ReplyTo) || p.ReplyTo == actor.AgentID)) {
			return localchat.PlanAnswer{}, localchat.ErrInvalid
		}
		at, ok := agentplan.Parse(p.Kind, req.RunAt, p.EventKey, p.IntervalMinutes, 128)
		if !ok {
			return localchat.PlanAnswer{}, localchat.ErrInvalid
		}
		p.FirstAtMS, p.NextAtMS = at, at
	case "list", "get", "pause", "resume", "stop":
		if p.Text != "" || p.Kind != "" || p.IntervalMinutes != 0 || p.EventKey != "" || p.ReplyTo != "" || req.RunAt != "" {
			return localchat.PlanAnswer{}, localchat.ErrInvalid
		}
		if req.Action == "list" || req.Action == "get" {
			if commandID != "" || p.Version != 0 || (req.Action == "list" && p.ID != "") {
				return localchat.PlanAnswer{}, localchat.ErrInvalid
			}
			return s.store.ReadLocalChatPlans(ctx, actor, p.ID)
		}
		if commandID == "" || p.Version <= 0 {
			return localchat.PlanAnswer{}, localchat.ErrInvalid
		}
	default:
		return localchat.PlanAnswer{}, localchat.ErrInvalid
	}
	return s.store.ChangeLocalChatPlan(ctx, actor, commandID, localchat.PlanChange{Action: req.Action, Plan: p})
}

// Signal executes a named event on behalf of the local Chat owner.
func (s *Service) Signal(ctx context.Context, chatID, ownerID, key, eventID string) error {
	if chatID == "" || ownerID == "" || !agentplan.ValidKey(key, 128, false) || !agentplan.ValidKey(eventID, 128, false) {
		return localchat.ErrInvalid
	}
	return s.store.SignalLocalChatPlan(ctx, chatID, ownerID, key, eventID)
}

// Dispatch materializes due local Chat turns in their owner's existing scheduler process.
func (s *Service) Dispatch(ctx context.Context) error {
	return s.store.DispatchLocalChatPlans(ctx)
}
