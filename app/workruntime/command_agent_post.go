package workruntime

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// AgentPost applies explicitly authorized notes from local Work agents.
type AgentPost struct {
	store workstate.AgentPostStore
	clock ports.Clock
}

// NewAgentPost wires the local posting-grant store.
func NewAgentPost(store workstate.AgentPostStore) *AgentPost { return &AgentPost{store: store} }

// WithClock sets the host clock used for local claims and their Work budgets.
func (uc *AgentPost) WithClock(c ports.Clock) *AgentPost {
	uc.clock = c
	return uc
}

// AgentPostGrantRequest holds one owner-granted local agent scope.
type AgentPostGrantRequest struct {
	WorkID          string
	OwnerID         string
	ParticipantID   string
	DigestHex       string
	Recipients      []string
	Broadcast       bool
	ReadInbox       bool
	ReadOwnProfile  bool
	Coordinate      bool
	WakeRecipient   string
	CreateAgents    int
	CreateWorks     int
	CreateChats     int
	InviteAgents    int
	ExecuteOwnTasks bool
	ScheduleOwn     bool
}

// Grant authorizes a credential digest for an explicit list of recipients and
// the optional local capabilities the owner chose.
func (uc *AgentPost) Grant(ctx context.Context, req AgentPostGrantRequest) error {
	if invalidPostingActor(req.ParticipantID) || len(req.Recipients) > work.MaxMessagesPerTurn {
		return fmt.Errorf("%w: an agent grant needs a team agent and at most %d recipients", work.ErrInvalid, work.MaxMessagesPerTurn)
	}
	if len(req.Recipients) == 0 {
		independent := req.ReadInbox || req.ReadOwnProfile || req.Coordinate || req.CreateAgents > 0 || req.CreateWorks > 0 || req.CreateChats > 0 || req.InviteAgents > 0 || req.ExecuteOwnTasks || req.ScheduleOwn
		if !independent || req.Broadcast || req.WakeRecipient != "" {
			return fmt.Errorf("%w: a grant without recipients needs an independent capability and allows no posting or wake", work.ErrInvalid)
		}
	}
	if req.CreateAgents < 0 || req.CreateWorks < 0 || req.CreateChats < 0 || req.InviteAgents < 0 {
		return fmt.Errorf("%w: local factory limits must be nonnegative", work.ErrInvalid)
	}
	digest, err := hex.DecodeString(req.DigestHex)
	if err != nil || len(digest) != 32 {
		return fmt.Errorf("%w: a posting grant needs a SHA-256 digest", work.ErrInvalid)
	}
	sorted := slices.Clone(req.Recipients)
	slices.Sort(sorted)
	for i, recipient := range sorted {
		if invalidPostingActor(recipient) || recipient == req.ParticipantID || (i > 0 && sorted[i-1] == recipient) {
			return fmt.Errorf("%w: a posting grant needs distinct team agents as recipients", work.ErrInvalid)
		}
	}
	if req.WakeRecipient != "" && !slices.Contains(sorted, req.WakeRecipient) {
		return fmt.Errorf("%w: a wake recipient must be an allowed recipient of the grant", work.ErrInvalid)
	}
	return uc.store.GrantAgentPost(ctx, req.WorkID, req.OwnerID, workstate.AgentPostGrant{
		ParticipantID: req.ParticipantID, Recipients: sorted, Broadcast: req.Broadcast, ReadInbox: req.ReadInbox, ReadOwnProfile: req.ReadOwnProfile, Coordinate: req.Coordinate,
		WakeRecipient: req.WakeRecipient, CreateAgents: req.CreateAgents, CreateWorks: req.CreateWorks, CreateChats: req.CreateChats, InviteAgents: req.InviteAgents, ExecuteOwnTasks: req.ExecuteOwnTasks, ScheduleOwn: req.ScheduleOwn, Digest: [32]byte(digest),
	})
}

// Revoke removes a local agent's posting grant.
func (uc *AgentPost) Revoke(ctx context.Context, workID, ownerID, participantID string) error {
	return uc.store.RevokeAgentPost(ctx, workID, ownerID, participantID)
}

// AgentPostRequest is one text note from a credentialed local agent.
type AgentPostRequest struct {
	WorkID        string
	CommandID     string
	ParticipantID string
	Credential    [32]byte
	RecipientID   string
	Broadcast     bool
	Request       bool
	Text          string
}

// Execute checks scoped authorization and records a note independently of Work
// attempts. A credential renewal preserves the agent's command ids.
func (uc *AgentPost) Execute(ctx context.Context, req AgentPostRequest) (CommandResult, error) {
	if invalidPostingActor(req.ParticipantID) || req.WorkID == "" || req.CommandID == "" ||
		(req.Broadcast == (req.RecipientID != "")) || (req.Broadcast && req.Request) || strings.TrimSpace(req.Text) == "" {
		return CommandResult{}, fmt.Errorf("%w: a post needs a work, an agent, a command id, text and one addressing mode", work.ErrInvalid)
	}
	receipt, state, err := uc.store.ApplyAgentPost(ctx, req.WorkID, req.ParticipantID, req.Credential, func(grant workstate.AgentPostGrant) (string, string, workstate.Transition, error) {
		to := []string{req.RecipientID}
		if req.Broadcast {
			if !grant.Broadcast {
				return "", "", nil, workstate.ErrAgentPostUnauthorized
			}
			to = grant.Recipients
		} else if !slices.Contains(grant.Recipients, req.RecipientID) {
			return "", "", nil, workstate.ErrAgentPostUnauthorized
		}
		if req.Request && grant.WakeRecipient != req.RecipientID {
			return "", "", nil, workstate.ErrAgentPostUnauthorized
		}
		ref := postingID("agent-post-", grant.ParticipantID, grant.AgentID, req.CommandID)
		notes := make([]work.OutMessage, 0, len(to))
		for _, recipient := range to {
			message := work.OutMessage{ID: postingID("agent-note-", ref, recipient), To: recipient, Kind: work.PeerNote, Text: req.Text}
			if req.Request {
				message.Kind = work.PeerRequest
				message.InboxItemID = postingID("agent-inbox-", ref, recipient)
			}
			notes = append(notes, message)
		}
		fp, err := fingerprint("AgentPost", struct {
			ParticipantID string
			AgentID       string
			Broadcast     bool
			Notes         []work.OutMessage
		}{grant.ParticipantID, grant.AgentID, req.Broadcast, notes})
		if err != nil {
			return "", "", nil, err
		}
		return ref, fp, func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
			return st.PostAgentMessages(ref, grant.ParticipantID, notes)
		}, nil
	})
	if receipt.CommandID != "" {
		receipt.CommandID = req.CommandID
	}
	return CommandResult{Receipt: receipt, State: state}, err
}

// ReadInbox returns only messages addressed to the authenticated agent after a
// durable journal sequence. Reading a page does not advance the Work cursor.
func (uc *AgentPost) ReadInbox(ctx context.Context, workID, participantID string, digest [32]byte, after int64, limit int) ([]work.PeerMessage, error) {
	if workID == "" || invalidPostingActor(participantID) || after < 0 || limit < 1 || limit > workv1.MaxAgentInboxPage+1 {
		return nil, fmt.Errorf("%w: an agent inbox read needs a work, an agent, a nonnegative cursor and a bounded limit", work.ErrInvalid)
	}
	return uc.store.ReadAgentInbox(ctx, workID, participantID, digest, after, limit)
}

func postingID(prefix string, parts ...string) string {
	// Base64url has no '.', so component boundaries remain unambiguous.
	encoded := make([]string, len(parts))
	for i, part := range parts {
		encoded[i] = base64.RawURLEncoding.EncodeToString([]byte(part))
	}
	return workids.Derived(prefix, strings.Join(encoded, "."))
}

func invalidPostingActor(id string) bool {
	return id == "" || strings.HasPrefix(id, work.ServiceIDPrefix) || refuseReserved(id) != nil
}
