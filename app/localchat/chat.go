// Package localchat implements scoped installed-core Chat actions.
package localchat

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/localchat"
)

// Service validates the local Chat contract before asking its store to authorize it.
type Service struct{ store localchat.Store }

// New wires local Chat to its installed store.
func New(store localchat.Store) *Service { return &Service{store: store} }

// Create registers a new Chat under an opt-in native factory grant.
func (s *Service) Create(ctx context.Context, scope localchat.FactoryScope, commandID string, draft localchat.Draft) (localchat.Creation, error) {
	n := len(draft.AgentIDs)
	if scope.WorkID == "" || !ordinaryAgent(scope.ParticipantID) || commandID == "" || n < 2 || n > localchat.MaxMembers ||
		(draft.Kind != localchat.Direct && draft.Kind != localchat.Group) || (draft.Kind == localchat.Direct && n != 2) {
		return localchat.Creation{}, fmt.Errorf("%w: a direct chat needs two agents and a group needs two to sixteen", localchat.ErrInvalid)
	}
	members, err := agentIDs(draft.AgentIDs, "")
	if err != nil {
		return localchat.Creation{}, err
	}
	draft.AgentIDs = members
	return s.store.CreateLocalChat(ctx, scope, commandID, draft)
}

// Grant permits selected operations by a single ordinary member of one Chat.
func (s *Service) Grant(ctx context.Context, ownerID string, grant localchat.Grant) error {
	if ownerID == "" || grant.ChatID == "" || !ordinaryAgent(grant.AgentID) || len(grant.Recipients) >= localchat.MaxMembers {
		return localchat.ErrInvalid
	}
	recipients, err := agentIDs(grant.Recipients, grant.AgentID)
	if err != nil {
		return err
	}
	if grant.ScheduleOwn && !grant.ExecuteOwnTurns {
		return fmt.Errorf("%w: a self-plan grant needs permission to claim its ready turn", localchat.ErrInvalid)
	}
	if len(recipients) == 0 && ((!grant.ReadHistory && !grant.ExecuteOwnTurns) || grant.Broadcast) {
		return fmt.Errorf("%w: use at least one recipient or an independent capability", localchat.ErrInvalid)
	}
	if grant.RequestRecipient != "" && !slices.Contains(recipients, grant.RequestRecipient) {
		return fmt.Errorf("%w: a request recipient must be an allowed recipient", localchat.ErrInvalid)
	}
	grant.Recipients = recipients
	return s.store.GrantLocalChat(ctx, ownerID, grant)
}

// Revoke removes a grant while keeping the Chat and its history.
func (s *Service) Revoke(ctx context.Context, ownerID, chatID, agentID string) error {
	if ownerID == "" || chatID == "" || !ordinaryAgent(agentID) {
		return localchat.ErrInvalid
	}
	return s.store.RevokeLocalChat(ctx, ownerID, chatID, agentID)
}

// Post records a note or an explicit one-recipient request as the scoped agent.
func (s *Service) Post(ctx context.Context, actor localchat.Principal, commandID string, in localchat.Post) (localchat.Receipt, error) {
	if actor.ChatID == "" || !ordinaryAgent(actor.AgentID) || commandID == "" || strings.HasPrefix(commandID, localchat.TurnResultCommandPrefix) ||
		in.Broadcast == (in.RecipientID != "") || (in.Request && in.Broadcast) ||
		(in.RecipientID != "" && (!ordinaryAgent(in.RecipientID) || in.RecipientID == actor.AgentID)) ||
		strings.TrimSpace(in.Text) == "" || len(in.Text) > localchat.MaxTextBytes || !utf8.ValidString(in.Text) || strings.ContainsRune(in.Text, 0) {
		return localchat.Receipt{}, fmt.Errorf("%w: post bounded text to one member or an allowed broadcast", localchat.ErrInvalid)
	}
	return s.store.PostLocalChat(ctx, actor, commandID, in)
}

// History reads the messages visible to the scoped agent after the given sequence.
func (s *Service) History(ctx context.Context, actor localchat.Principal, after int64, limit int) ([]localchat.Message, error) {
	if actor.ChatID == "" || !ordinaryAgent(actor.AgentID) || after < 0 || limit < 1 || limit > localchat.MaxPage+1 {
		return nil, localchat.ErrInvalid
	}
	return s.store.ReadLocalChat(ctx, actor, after, limit)
}

func ordinaryAgent(id string) bool { return id != "" && !strings.HasPrefix(id, "svc:") }

func agentIDs(ids []string, except string) ([]string, error) {
	sorted := slices.Clone(ids)
	slices.Sort(sorted)
	for i, id := range sorted {
		if !ordinaryAgent(id) || id == except || (i > 0 && id == sorted[i-1]) {
			return nil, fmt.Errorf("%w: choose distinct ordinary agent IDs", localchat.ErrInvalid)
		}
	}
	return sorted, nil
}
