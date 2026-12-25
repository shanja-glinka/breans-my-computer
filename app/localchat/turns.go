package localchat

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/localchat"
)

// Ready lists the claimable turns of this Chat credential, separately from messages.
func (s *Service) Ready(ctx context.Context, actor localchat.Principal) ([]localchat.ReadyTurn, error) {
	if actor.ChatID == "" || !ordinaryAgent(actor.AgentID) {
		return nil, localchat.ErrInvalid
	}
	return s.store.ReadLocalChatReady(ctx, actor)
}

// Claim leases one exact turn by a stable request ID.
func (s *Service) Claim(ctx context.Context, actor localchat.Principal, requestID, turnID string) (localchat.Claim, error) {
	if actor.ChatID == "" || !ordinaryAgent(actor.AgentID) || requestID == "" || turnID == "" {
		return localchat.Claim{}, localchat.ErrInvalid
	}
	return s.store.ClaimLocalChatTurn(ctx, actor, requestID, turnID)
}

// Complete closes one live turn, quietly or with a reply within the current grant.
func (s *Service) Complete(ctx context.Context, actor localchat.Principal, requestID string, in localchat.Completion) (localchat.CompletedTurn, error) {
	if actor.ChatID == "" || !ordinaryAgent(actor.AgentID) || requestID == "" || in.TurnID == "" || in.LeaseID == "" ||
		len(in.Text) > localchat.MaxTextBytes || !utf8.ValidString(in.Text) || strings.ContainsRune(in.Text, 0) ||
		(in.Text != "" && strings.TrimSpace(in.Text) == "") {
		return localchat.CompletedTurn{}, localchat.ErrInvalid
	}
	return s.store.CompleteLocalChatTurn(ctx, actor, requestID, in)
}
