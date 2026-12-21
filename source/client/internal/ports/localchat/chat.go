// Package localchat defines the installed core's local conversation storage contract.
package localchat

import (
	"context"
	"errors"
	"time"
)

var (
	// ErrInvalid reports a malformed local Chat action.
	ErrInvalid = errors.New("invalid local chat action")
	// ErrUnauthorized means that the credential does not cover the actor or action.
	ErrUnauthorized = errors.New("local chat action is outside the grant")
	// ErrConflict reports a different action under a previously used command ID.
	ErrConflict = errors.New("local chat command id is already in use")
	// ErrCreationLimit reports that the originating grant or installation reached its local Chat creation limit.
	ErrCreationLimit = errors.New("local chat creation limit reached")
)

const (
	// MaxMembers limits the immutable Chat roster and each permitted broadcast.
	MaxMembers = 16
	// MaxTextBytes limits one Chat message.
	MaxTextBytes = 4096
	// MaxPage bounds a page of scoped messages.
	MaxPage = 20
	// InstallCreationLimit limits the number of Chats created by one installation in a rolling window.
	InstallCreationLimit = 10
	// InstallCreationWindow is the aggregate admission window for local Chats.
	InstallCreationWindow = time.Hour
)

// Kind distinguishes a direct Chat from a group Chat.
type Kind string

const (
	// Direct is a Chat with exactly two agents.
	Direct Kind = "direct"
	// Group is a Chat whose fixed roster may contain more than two agents.
	Group Kind = "group"
)

// FactoryScope authenticates the native creator with its existing local factory grant.
type FactoryScope struct {
	WorkID, ParticipantID string
	Digest                [32]byte
}

// Draft is the immutable mode and roster of a new Chat.
type Draft struct {
	Kind     Kind
	AgentIDs []string
}

// Creation is the original local Chat identity or an exact replay.
type Creation struct {
	ChatID   string
	Kind     Kind
	Replayed bool
}

// Principal names the exact Chat and agent of an issued credential.
type Principal struct {
	ChatID, AgentID string
	Digest          [32]byte
}

// Grant records the owner's allowed local actions for one immutable roster revision.
type Grant struct {
	Principal
	Recipients       []string
	Broadcast        bool
	ReadHistory      bool
	ExecuteOwnTurns  bool
	ScheduleOwn      bool
	OwnerID          string
	Revision         int64
	HistoryAfter     int64
	RequestRecipient string
}

// Post carries a single note or a request for a separate, ready recipient turn.
type Post struct {
	RecipientID string
	Broadcast   bool
	Request     bool
	Text        string
}

// Receipt identifies the stored message and its optional ready turn.
type Receipt struct {
	Seq      int64
	TurnID   string
	Replayed bool
}

// Message is visible to the author and its exact recipients when their credential can read its sequence.
type Message struct {
	Seq       int64
	SenderID  string
	Text      string
	Broadcast bool
	Request   bool
	TurnID    string
}

// Store applies scoped actions and preserves their authority and idempotency within a transaction.
type Store interface {
	CreateLocalChat(context.Context, FactoryScope, string, Draft) (Creation, error)
	GrantLocalChat(context.Context, string, Grant) error
	RevokeLocalChat(context.Context, string, string, string) error
	PostLocalChat(context.Context, Principal, string, Post) (Receipt, error)
	ReadLocalChat(context.Context, Principal, int64, int) ([]Message, error)
	ReadLocalChatReady(context.Context, Principal) ([]ReadyTurn, error)
	ClaimLocalChatTurn(context.Context, Principal, string, string) (Claim, error)
	CompleteLocalChatTurn(context.Context, Principal, string, Completion) (CompletedTurn, error)
	ReadLocalChatPlans(context.Context, Principal, string) (PlanAnswer, error)
	ChangeLocalChatPlan(context.Context, Principal, string, PlanChange) (PlanAnswer, error)
	SignalLocalChatPlan(context.Context, string, string, string, string) error
	DispatchLocalChatPlans(context.Context) error
}
