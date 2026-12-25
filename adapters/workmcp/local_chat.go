package workmcp

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localchatv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

type createLocalChatArgs struct {
	Kind      string   `json:"kind" jsonschema:"direct for exactly two agents or group for up to sixteen agents"`
	AgentIDs  []string `json:"agent_ids" jsonschema:"agent definitions created by this exact factory scope"`
	CommandID string   `json:"command_id,omitempty" jsonschema:"stable id. Retry using the same id and roster"`
}

type localChatPostArgs struct {
	RecipientID string `json:"recipient_id,omitempty" jsonschema:"one allowed recipient. Omit for an explicitly allowed broadcast"`
	Broadcast   bool   `json:"broadcast,omitempty" jsonschema:"send one note to every member selected by the grant"`
	Request     bool   `json:"request,omitempty" jsonschema:"create one ready turn for the specifically allowed request recipient"`
	Text        string `json:"text" jsonschema:"text of the chat message"`
	CommandID   string `json:"command_id,omitempty" jsonschema:"stable id. Retry using the same id and arguments"`
}

type localChatHistoryArgs struct {
	After int64 `json:"after_seq,omitempty" jsonschema:"exclusive cursor from the previous history response"`
	Limit int   `json:"limit,omitempty" jsonschema:"number of messages to return, from 1 to 20"`
}

func addLocalChatFactory(srv *mcp.Server, t *tools, credential workv1.AgentPostCredential) {
	if !credential.CreateChats {
		return
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "work_agent_create_chat",
		Description: "Create a direct or group local Chat using your own local agent definitions. The owner issues separate Chat credentials for its members.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args createLocalChatArgs) (*mcp.CallToolResult, any, error) {
		return t.agentMutation(ctx, credential, localchatv1.OpCreate, args.CommandID, localchatv1.CreatePayload{
			Secret: credential.Secret, Kind: args.Kind, AgentIDs: args.AgentIDs,
		})
	})
}

// NewLocalChat exposes only the independent local Chat tools for one credential.
func NewLocalChat(caller Caller, ids ports.IDGenerator, credential workv1.AgentPostCredential) *mcp.Server {
	t := &tools{caller: caller, ids: ids}
	srv := mcp.NewServer(&mcp.Implementation{Name: "breans-local-chat", Version: "1"}, nil)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "chat_agent_post",
		Description: "Write as this Chat member to one allowed agent or an explicitly allowed broadcast. An authorized direct request records a ready recipient turn.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args localChatPostArgs) (*mcp.CallToolResult, any, error) {
		ref, err := t.commandID(args.CommandID)
		if err != nil {
			return toolError("the chat command ID could not be generated"), nil, nil
		}
		p, err := json.Marshal(localchatv1.PostPayload{ //nolint:gosec // the credential goes only through the owner's socket
			Secret: credential.Secret, RecipientID: args.RecipientID, Broadcast: args.Broadcast, Request: args.Request, Text: args.Text,
		})
		if err != nil {
			return toolError("the chat post could not be encoded"), nil, nil
		}
		return t.send(ctx, workv1.Request{Op: localchatv1.OpPost, ChatID: credential.ChatID, Actor: credential.ParticipantID, CommandID: ref, Payload: p})
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "chat_agent_inbox",
		Description: "Read your authored and addressed Chat messages, including ready turns addressed to you. Store next_after_seq after processing each page.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args localChatHistoryArgs) (*mcp.CallToolResult, any, error) {
		p, err := json.Marshal(localchatv1.HistoryPayload{Secret: credential.Secret, After: args.After, Limit: args.Limit}) //nolint:gosec // the credential goes only through the owner's socket
		if err != nil {
			return toolError("the chat inbox request could not be encoded"), nil, nil
		}
		return t.read(ctx, workv1.Request{Op: localchatv1.OpHistory, ChatID: credential.ChatID, Actor: credential.ParticipantID, Payload: p})
	})
	addLocalChatTurns(srv, t, credential)
	addLocalChatPlans(srv, t, credential)
	return srv
}
