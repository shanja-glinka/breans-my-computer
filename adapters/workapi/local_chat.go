package workapi

import (
	"context"
	"encoding/hex"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localchatv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/localchat"
)

func localChatOp(op string) bool {
	switch op {
	case localchatv1.OpCreate, localchatv1.OpGrant, localchatv1.OpRevoke, localchatv1.OpPost, localchatv1.OpHistory,
		localchatv1.OpReady, localchatv1.OpClaim, localchatv1.OpComplete, localchatv1.OpPlan, localchatv1.OpPlanEvent:
		return true
	default:
		return false
	}
}

func (s *Server) localChat(ctx context.Context, req workv1.Request) workv1.Response {
	if s.deps.LocalChat == nil {
		return failed(workv1.CodeUnknownOp, "local chats are unavailable")
	}
	if req.Op == localchatv1.OpCreate && req.ChatID == "" {
		return s.createLocalChat(ctx, req)
	}
	if req.WorkID != "" || req.ChatID == "" {
		return failed(workv1.CodeInvalidRequest, "supply the chat id for this action")
	}
	switch req.Op {
	case localchatv1.OpGrant, localchatv1.OpRevoke:
		return s.localChatGrant(ctx, req)
	case localchatv1.OpPost:
		return s.postLocalChat(ctx, req)
	case localchatv1.OpHistory:
		return s.localChatHistory(ctx, req)
	case localchatv1.OpReady, localchatv1.OpClaim, localchatv1.OpComplete:
		return s.localChatTurn(ctx, req)
	case localchatv1.OpPlan, localchatv1.OpPlanEvent:
		return s.localChatPlan(ctx, req)
	default:
		return failed(workv1.CodeInvalidRequest, "a chat creation needs its factory scope")
	}
}

func (s *Server) createLocalChat(ctx context.Context, req workv1.Request) workv1.Response {
	var p localchatv1.CreatePayload
	if decodeStrict(req.Payload, &p) != nil || checkIDs(p.AgentIDs...) != nil {
		return failed(workv1.CodeInvalidRequest, localchat.ErrInvalid.Error())
	}
	digest, ok := agentPostingDigest(p.Secret)
	if !ok {
		return localChatReply(nil, localchat.ErrUnauthorized)
	}
	r, err := s.deps.LocalChat.Create(ctx, localchat.FactoryScope{WorkID: req.WorkID, ParticipantID: req.Actor, Digest: digest},
		req.CommandID, localchat.Draft{Kind: localchat.Kind(p.Kind), AgentIDs: p.AgentIDs})
	return localChatReply(&localchatv1.Answer{Created: &localchatv1.Creation{ChatID: r.ChatID, Kind: string(r.Kind), Replayed: r.Replayed}}, err)
}

func (s *Server) localChatGrant(ctx context.Context, req workv1.Request) workv1.Response {
	if req.CommandID != "" {
		return failed(workv1.CodeInvalidRequest, localchat.ErrInvalid.Error())
	}
	if req.Op == localchatv1.OpRevoke {
		var p localchatv1.RevokePayload
		if decodeStrict(req.Payload, &p) != nil || checkID(p.AgentID) != nil {
			return failed(workv1.CodeInvalidRequest, localchat.ErrInvalid.Error())
		}
		return localChatReply(&localchatv1.Answer{Recorded: true}, s.deps.LocalChat.Revoke(ctx, req.Actor, req.ChatID, p.AgentID))
	}
	var p localchatv1.GrantPayload
	if decodeStrict(req.Payload, &p) != nil || checkIDs(p.AgentID, p.RequestRecipient) != nil || checkIDs(p.Recipients...) != nil {
		return failed(workv1.CodeInvalidRequest, localchat.ErrInvalid.Error())
	}
	digest, err := hex.DecodeString(p.Digest)
	if err != nil || len(digest) != 32 {
		return failed(workv1.CodeInvalidRequest, "a chat grant needs a SHA-256 digest")
	}
	grant := localchat.Grant{Recipients: p.Recipients, Broadcast: p.Broadcast, ReadHistory: p.ReadHistory, ExecuteOwnTurns: p.ExecuteOwnTurns, ScheduleOwn: p.ScheduleOwn, RequestRecipient: p.RequestRecipient}
	grant.ChatID, grant.AgentID, grant.Digest = req.ChatID, p.AgentID, [32]byte(digest)
	err = s.deps.LocalChat.Grant(ctx, req.Actor, grant)
	return localChatReply(&localchatv1.Answer{Recorded: true}, err)
}

func (s *Server) postLocalChat(ctx context.Context, req workv1.Request) workv1.Response {
	var p localchatv1.PostPayload
	if decodeStrict(req.Payload, &p) != nil || checkID(p.RecipientID) != nil {
		return failed(workv1.CodeInvalidRequest, localchat.ErrInvalid.Error())
	}
	digest, ok := agentPostingDigest(p.Secret)
	if !ok {
		return localChatReply(nil, localchat.ErrUnauthorized)
	}
	r, err := s.deps.LocalChat.Post(ctx, localchat.Principal{ChatID: req.ChatID, AgentID: req.Actor, Digest: digest}, req.CommandID,
		localchat.Post{RecipientID: p.RecipientID, Broadcast: p.Broadcast, Request: p.Request, Text: p.Text})
	return localChatReply(&localchatv1.Answer{Posted: &localchatv1.Receipt{Seq: r.Seq, TurnID: r.TurnID, Replayed: r.Replayed}}, err)
}

func (s *Server) localChatHistory(ctx context.Context, req workv1.Request) workv1.Response {
	var p localchatv1.HistoryPayload
	if req.CommandID != "" || decodeStrict(req.Payload, &p) != nil || p.Limit < 0 || p.Limit > localchat.MaxPage {
		return failed(workv1.CodeInvalidRequest, localchat.ErrInvalid.Error())
	}
	digest, ok := agentPostingDigest(p.Secret)
	if !ok {
		return localChatReply(nil, localchat.ErrUnauthorized)
	}
	if p.Limit == 0 {
		p.Limit = localchat.MaxPage
	}
	rows, err := s.deps.LocalChat.History(ctx, localchat.Principal{ChatID: req.ChatID, AgentID: req.Actor, Digest: digest}, p.After, p.Limit+1)
	if err != nil {
		return localChatReply(nil, err)
	}
	n := min(p.Limit, len(rows))
	page := localchatv1.Page{Messages: make([]localchatv1.Message, 0, n), NextAfter: p.After, HasMore: len(rows) > n}
	for _, m := range rows[:n] {
		page.Messages = append(page.Messages, localchatv1.Message{Seq: m.Seq, SenderID: m.SenderID, Text: m.Text, Broadcast: m.Broadcast, Request: m.Request, TurnID: m.TurnID})
		page.NextAfter = m.Seq
	}
	return localChatReply(&localchatv1.Answer{History: &page}, nil)
}

func localChatReply(answer *localchatv1.Answer, err error) workv1.Response {
	switch {
	case err == nil:
		return workv1.Response{V: workv1.Version, LocalChat: answer}
	case errors.Is(err, localchat.ErrUnauthorized):
		return failed(workv1.CodeUnauthorized, localchat.ErrUnauthorized.Error())
	case errors.Is(err, localchat.ErrInvalid):
		return failed(workv1.CodeInvalidRequest, err.Error())
	case errors.Is(err, localchat.ErrConflict):
		return failed(workv1.CodeFingerprintMismatch, localchat.ErrConflict.Error())
	case errors.Is(err, localchat.ErrPlanLimit):
		return failed(localchatv1.CodePlanLimit, localchat.ErrPlanLimit.Error())
	case errors.Is(err, localchat.ErrPlanRevision):
		return failed(localchatv1.CodePlanConflict, localchat.ErrPlanRevision.Error())
	case errors.Is(err, localchat.ErrTurnUnavailable):
		return failed(localchatv1.CodeTurnUnavailable, localchat.ErrTurnUnavailable.Error())
	case errors.Is(err, localchat.ErrCreationLimit):
		return failed(localchatv1.CodeCreationLimit, localchat.ErrCreationLimit.Error())
	default:
		return failed(workv1.CodeInternal, "local chat storage error")
	}
}
