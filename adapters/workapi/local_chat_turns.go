package workapi

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localchatv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/localchat"
)

func (s *Server) localChatTurn(ctx context.Context, req workv1.Request) workv1.Response {
	actor := localchat.Principal{ChatID: req.ChatID, AgentID: req.Actor}
	var secret string
	var turn localchat.Completion
	switch req.Op {
	case localchatv1.OpReady:
		var p localchatv1.ReadyPayload
		if req.CommandID != "" || decodeStrict(req.Payload, &p) != nil {
			return failed(workv1.CodeInvalidRequest, localchat.ErrInvalid.Error())
		}
		secret = p.Secret
	case localchatv1.OpClaim:
		var p localchatv1.ClaimPayload
		if decodeStrict(req.Payload, &p) != nil || checkID(p.TurnID) != nil {
			return failed(workv1.CodeInvalidRequest, localchat.ErrInvalid.Error())
		}
		secret, turn.TurnID = p.Secret, p.TurnID
	case localchatv1.OpComplete:
		var p localchatv1.CompletePayload
		if decodeStrict(req.Payload, &p) != nil || checkIDs(p.TurnID, p.LeaseID) != nil {
			return failed(workv1.CodeInvalidRequest, localchat.ErrInvalid.Error())
		}
		secret = p.Secret
		turn = localchat.Completion{TurnID: p.TurnID, LeaseID: p.LeaseID, Text: p.Text}
	}
	digest, ok := agentPostingDigest(secret)
	if !ok {
		return localChatReply(nil, localchat.ErrUnauthorized)
	}
	actor.Digest = digest
	switch req.Op {
	case localchatv1.OpReady:
		ready, err := s.deps.LocalChat.Ready(ctx, actor)
		rows := make([]localchatv1.ReadyTurn, 0, len(ready))
		for _, row := range ready {
			rows = append(rows, localchatv1.ReadyTurn{ID: row.ID, Kind: row.Kind})
		}
		return localChatReply(&localchatv1.Answer{Ready: &rows}, err)
	case localchatv1.OpClaim:
		claim, err := s.deps.LocalChat.Claim(ctx, actor, req.CommandID, turn.TurnID)
		return localChatReply(&localchatv1.Answer{Claim: &localchatv1.TurnClaim{
			TurnID: claim.TurnID, Kind: claim.Kind, LeaseID: claim.LeaseID, LeaseUntilMS: claim.LeaseUntilMS,
			Active: claim.Active, Replayed: claim.Replayed, Goal: claim.Goal,
		}}, err)
	default:
		end, err := s.deps.LocalChat.Complete(ctx, actor, req.CommandID, turn)
		return localChatReply(&localchatv1.Answer{Completed: &localchatv1.TurnCompletion{
			TurnID: end.TurnID, MessageSeq: end.MessageSeq, Replayed: end.Replayed,
		}}, err)
	}
}
