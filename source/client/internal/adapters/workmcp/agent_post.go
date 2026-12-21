package workmcp

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

type agentInboxArgs struct {
	After int64 `json:"after_seq,omitempty" jsonschema:"exclusive sequence from the previous page; leave empty to start at the beginning" `
	Limit int   `json:"limit,omitempty" jsonschema:"number of messages, 1 to 100; defaults to 20" `
}

type agentPostArgs struct {
	RecipientID string `json:"recipient_id,omitempty" jsonschema:"one explicitly allowed recipient; omit for an explicitly allowed broadcast"`
	Broadcast   bool   `json:"broadcast,omitempty" jsonschema:"send to the grant recipients; select exactly one addressing mode"`
	Request     bool   `json:"request,omitempty" jsonschema:"request one permitted recipient to handle the message in its Work inbox; cannot be broadcast"`
	Text        string `json:"text" jsonschema:"the text of the note"`
	CommandID   string `json:"command_id,omitempty" jsonschema:"stable command id; if omitted the result carries the generated id for retry"`
}

// NewAgentPoster exposes scoped agent notes and inbox reading over stdio. The participant, work
// and credential come from the owner-provided configuration, outside MCP input.
func NewAgentPoster(caller Caller, ids ports.IDGenerator, credential workv1.AgentPostCredential) *mcp.Server {
	t := &tools{caller: caller, ids: ids}
	srv := mcp.NewServer(&mcp.Implementation{Name: "breans-work-agent", Version: "1"}, nil)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "work_agent_post",
		Description: "Post a note as this Work agent. Use one permitted recipient or a permitted broadcast. For an explicitly granted recipient, request opens or reuses its Work inbox. The receipt is returned with its command id. Retry the same note with the same command id.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args agentPostArgs) (*mcp.CallToolResult, any, error) {
		id, err := t.commandID(args.CommandID)
		if err != nil {
			return resultOf(commandResult{Failure: "the command id could not be generated"}, true), nil, nil
		}
		payload, err := json.Marshal(workv1.AgentPostPayload{ //nolint:gosec // the credential goes only to the owner socket, outside MCP input and output
			Secret: credential.Secret, RecipientID: args.RecipientID, Broadcast: args.Broadcast, Request: args.Request, Text: args.Text,
		})
		if err != nil {
			return resultOf(commandResult{CommandID: id, Failure: "the note could not be encoded"}, true), nil, nil
		}
		return t.send(ctx, workv1.Request{
			Op: workv1.OpAgentPost, WorkID: credential.WorkID, Actor: credential.ParticipantID, CommandID: id, Payload: payload,
		})
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "work_agent_inbox",
		Description: "Read a page of messages addressed to this Work agent. Requires the owner's inbox-read grant. Store next_after_seq after processing the page and pass it as after_seq. Reading does not acknowledge the messages.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args agentInboxArgs) (*mcp.CallToolResult, any, error) {
		payload, err := json.Marshal(workv1.AgentInboxPayload{Secret: credential.Secret, After: args.After, Limit: args.Limit}) //nolint:gosec // the credential goes only to the owner socket, outside MCP input and output
		if err != nil {
			return toolError("the inbox request could not be encoded"), nil, nil
		}
		return t.read(ctx, workv1.Request{Op: workv1.OpAgentInbox, WorkID: credential.WorkID, Actor: credential.ParticipantID, Payload: payload})
	})
	if credential.Coordinate {
		addLocalCoordination(srv, t, credential)
	}
	addLocalFactory(srv, t, credential)
	addLocalChatFactory(srv, t, credential)
	if credential.ExecuteOwnTasks {
		addLocalExecutor(srv, t, credential)
	}
	addLocalPlans(srv, t, credential)
	return srv
}
