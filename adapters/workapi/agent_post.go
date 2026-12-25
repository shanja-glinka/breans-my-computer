package workapi

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// AgentPosts applies the local posting-grant commands and scoped note requests.
type AgentPosts interface {
	Grant(ctx context.Context, req workruntime.AgentPostGrantRequest) error
	Revoke(ctx context.Context, workID, ownerID, participantID string) error
	ReadOwnProfile(ctx context.Context, workID, participantID string, digest [32]byte) (workstate.LocalAgentProfile, error)
	ReadInbox(ctx context.Context, workID, participantID string, digest [32]byte, after int64, limit int) ([]work.PeerMessage, error)
	Execute(ctx context.Context, req workruntime.AgentPostRequest) (workruntime.CommandResult, error)
	ReadCoordination(ctx context.Context, workID, participantID string, digest [32]byte, after int64, limit int) ([]work.LocalCoordinationItem, error)
	Coordinate(ctx context.Context, req workruntime.AgentCoordinationRequest) (workruntime.CommandResult, error)
	CreateLocal(ctx context.Context, req workruntime.AgentFactoryRequest) (workstate.LocalFactoryReceipt, error)
	ReadReady(ctx context.Context, workID, participantID string, digest [32]byte, after int64, limit int) ([]work.Item, error)
	ExecuteLocal(ctx context.Context, req workruntime.LocalExecutionRequest) (workruntime.LocalExecutionResult, error)
}

func (s *Server) grantAgentPost(ctx context.Context, req workv1.Request) workv1.Response {
	var p workv1.AgentPostGrantPayload
	if req.WorkID == "" || req.Actor == "" || req.CommandID != "" || decodeStrict(req.Payload, &p) != nil ||
		checkIDs(p.ParticipantID, p.WakeRecipient) != nil || checkIDs(p.Recipients...) != nil {
		return failed(workv1.CodeInvalidRequest, "a posting grant names a work, its owner, the agent and its allowed recipients")
	}
	return agentPostReply(workruntime.CommandResult{}, s.deps.AgentPosts.Grant(ctx, workruntime.AgentPostGrantRequest{
		WorkID: req.WorkID, OwnerID: req.Actor, ParticipantID: p.ParticipantID, DigestHex: p.Digest, Recipients: p.Recipients,
		Broadcast: p.Broadcast, ReadInbox: p.ReadInbox, ReadOwnProfile: p.ReadOwnProfile, Coordinate: p.Coordinate, WakeRecipient: p.WakeRecipient,
		CreateAgents: p.CreateAgents, CreateWorks: p.CreateWorks, CreateChats: p.CreateChats, InviteAgents: p.InviteAgents, ExecuteOwnTasks: p.ExecuteOwnTasks, ScheduleOwn: p.ScheduleOwn,
	}))
}

func (s *Server) revokeAgentPost(ctx context.Context, req workv1.Request) workv1.Response {
	var p workv1.AgentPostRevokePayload
	if req.WorkID == "" || req.Actor == "" || req.CommandID != "" || decodeStrict(req.Payload, &p) != nil ||
		p.ParticipantID == "" || checkID(p.ParticipantID) != nil {
		return failed(workv1.CodeInvalidRequest, "a posting grant revocation names a work, its owner and the agent")
	}
	return agentPostReply(workruntime.CommandResult{}, s.deps.AgentPosts.Revoke(ctx, req.WorkID, req.Actor, p.ParticipantID))
}

func (s *Server) agentPost(ctx context.Context, req workv1.Request) workv1.Response {
	var p workv1.AgentPostPayload
	if decodeStrict(req.Payload, &p) != nil || checkID(p.RecipientID) != nil || checkBody(p.Text) != nil {
		return failed(workv1.CodeInvalidRequest, "the note does not fit the agent posting protocol")
	}
	digest, ok := agentPostingDigest(p.Secret)
	if !ok {
		return unauthorizedAgentPost()
	}
	res, err := s.deps.AgentPosts.Execute(ctx, workruntime.AgentPostRequest{
		WorkID: req.WorkID, CommandID: req.CommandID, ParticipantID: req.Actor, Credential: digest,
		RecipientID: p.RecipientID, Broadcast: p.Broadcast, Request: p.Request, Text: p.Text,
	})
	return agentPostReply(res, err)
}

func (s *Server) agentInbox(ctx context.Context, req workv1.Request) workv1.Response {
	var p workv1.AgentInboxPayload
	if req.CommandID != "" || decodeStrict(req.Payload, &p) != nil || p.After < 0 || p.Limit < 0 || p.Limit > workv1.MaxAgentInboxPage {
		return failed(workv1.CodeInvalidRequest, "an inbox request needs an optional nonnegative cursor and bounded page size")
	}
	digest, ok := agentPostingDigest(p.Secret)
	if !ok {
		return unauthorizedAgentPost()
	}
	if p.Limit == 0 {
		p.Limit = 20
	}
	rows, err := s.deps.AgentPosts.ReadInbox(ctx, req.WorkID, req.Actor, digest, p.After, p.Limit+1)
	if err != nil {
		return agentPostReply(workruntime.CommandResult{}, err)
	}
	page := workv1.AgentInboxPage{Messages: make([]workv1.AgentInboxMessage, 0, min(p.Limit, len(rows))), NextAfter: p.After, HasMore: len(rows) > p.Limit}
	for _, m := range rows[:min(p.Limit, len(rows))] {
		page.Messages = append(page.Messages, workv1.AgentInboxMessage{
			ID: m.ID, From: m.From, Kind: string(m.Kind), Text: m.Text, ReplyTo: m.ReplyTo, QuestionID: m.QuestionID, Seq: m.Seq,
		})
		page.NextAfter = m.Seq
	}
	return workv1.Response{V: workv1.Version, AgentInbox: &page}
}

func agentPostingDigest(encoded string) ([32]byte, bool) {
	secret, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || len(secret) != 32 {
		return [32]byte{}, false
	}
	return sha256.Sum256(secret), true
}

func agentPostReply(res workruntime.CommandResult, err error) workv1.Response {
	if errors.Is(err, workstate.ErrAgentPostUnauthorized) {
		return unauthorizedAgentPost()
	}
	return commandReply(res, err, commandPayload{})
}

func unauthorizedAgentPost() workv1.Response {
	return failed(workv1.CodeUnauthorized, "the local agent is not authorized for that request")
}
