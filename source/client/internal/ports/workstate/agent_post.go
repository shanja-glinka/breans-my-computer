package workstate

import (
	"context"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// ErrAgentPostUnauthorized reports that the caller has no live grant to post as
// the named agent in the work.
var ErrAgentPostUnauthorized = errors.New("work agent post is not authorized")

// AgentPostGrant authorizes a credential to address an explicit set of team
// participants. Digest is the hash of the bearer credential and is never part of
// the domain state or journal.
type AgentPostGrant struct {
	ParticipantID string
	// AgentID is the registered agent identity resolved by the store when it checks a grant.
	AgentID         string
	OwnerID         string
	Recipients      []string
	Broadcast       bool
	WakeRecipient   string
	ReadInbox       bool
	ReadOwnProfile  bool
	Coordinate      bool
	CreateAgents    int
	CreateWorks     int
	CreateChats     int
	InviteAgents    int
	ExecuteOwnTasks bool
	ScheduleOwn     bool
	InboxAfter      int64
	Digest          [32]byte
}

// AgentPostStore manages local posting grants. Checking a grant and its
// permissions for a post, including an exact replay, occurs in the same
// transaction as the journal and receipt.
type AgentPostStore interface {
	GrantAgentPost(ctx context.Context, workID, ownerID string, grant AgentPostGrant) error
	RevokeAgentPost(ctx context.Context, workID, ownerID, participantID string) error
	ReadAgentInbox(ctx context.Context, workID, participantID string, digest [32]byte, after int64, limit int) ([]work.PeerMessage, error)
	ReadOwnProfile(ctx context.Context, workID, participantID string, digest [32]byte) (LocalAgentProfile, error)
	ReadLocalCoordination(ctx context.Context, workID, participantID string, digest [32]byte, after int64, limit int) ([]work.LocalCoordinationItem, error)
	ReadLocalReady(ctx context.Context, workID, participantID string, digest [32]byte, after int64, limit int) ([]work.Item, error)
	ApplyLocalFactory(ctx context.Context, workID, participantID, commandID string, digest [32]byte,
		prepare func(AgentPostGrant) (LocalFactoryDraft, error)) (LocalFactoryReceipt, error)
	ApplyAgentPost(ctx context.Context, workID, participantID string, digest [32]byte,
		prepare func(AgentPostGrant) (commandID, fingerprint string, fn Transition, err error)) (Receipt, work.State, error)
}

// LocalCooperatorRegistrationStore commits an owner-selected cooperator under an unused Work configuration revision.
type LocalCooperatorRegistrationStore interface {
	ApplyLocalCooperatorRegistration(ctx context.Context, workID, commandID, fingerprint, revision string, apply Transition) (Receipt, work.State, error)
}
