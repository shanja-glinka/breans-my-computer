package workmcp

import (
	"context"
	"encoding/json"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localchatv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

type claimChatTurnArgs struct {
	TurnID    string `json:"turn_id" jsonschema:"id of this agent's ready Chat turn"`
	RequestID string `json:"request_id" jsonschema:"stable id for the lease attempt. Retry with the same id and turn"`
}

type completeChatTurnArgs struct {
	TurnID    string `json:"turn_id" jsonschema:"id of this agent's claimed Chat turn"`
	LeaseID   string `json:"lease_id" jsonschema:"lease id returned by the claim"`
	Text      string `json:"text,omitempty" jsonschema:"reply to the fixed recipient. Omit for quiet completion"`
	RequestID string `json:"request_id" jsonschema:"stable id for completion. Retry with exactly the same arguments"`
}

func addLocalChatTurns(srv *mcp.Server, t *tools, credential workv1.AgentPostCredential) {
	if !credential.ExecuteChatTurns {
		return
	}
	ready := func() (workv1.Request, error) {
		return scopedChatRequest(credential, localchatv1.OpReady, "", localchatv1.ReadyPayload{Secret: credential.Secret})
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name: "chat_agent_ready", Description: "List the ready Chat turns addressed to this agent.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		req, err := ready()
		if err != nil {
			return toolError("the chat ready read could not be encoded"), nil, nil
		}
		return t.read(ctx, req)
	})
	var waiting atomic.Bool
	mcp.AddTool(srv, &mcp.Tool{
		Name: "chat_agent_wait_ready", Description: "Wait for an exact addressed ready Chat turn for this agent. One wait at a time.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args waitLocalReadyArgs) (*mcp.CallToolResult, any, error) {
		if args.TimeoutMS < 1 || args.TimeoutMS > maxResultWaitMS {
			return toolError("timeout_ms must be between 1 and 300000"), nil, nil
		}
		if !waiting.CompareAndSwap(false, true) {
			return toolError("this client already has a ready wait"), nil, nil
		}
		defer waiting.Store(false)
		req, err := ready()
		if err != nil {
			return toolError("the chat ready wait could not be encoded"), nil, nil
		}
		return t.waitReady(ctx, req, args.TimeoutMS, func(resp workv1.Response) (bool, bool) {
			if resp.LocalChat == nil || resp.LocalChat.Ready == nil {
				return false, false
			}
			return true, len(*resp.LocalChat.Ready) > 0
		})
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name: "chat_agent_claim", Description: "Acquire one exact addressed Chat turn and read its goal. Retry with the original request id to recover the lease.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args claimChatTurnArgs) (*mcp.CallToolResult, any, error) {
		return t.chatTurnMutation(ctx, credential, localchatv1.OpClaim, args.RequestID, localchatv1.ClaimPayload{Secret: credential.Secret, TurnID: args.TurnID})
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name: "chat_agent_complete", Description: "Finish one active Chat lease quietly or post one reply as this agent to its fixed recipient, if the grant allows.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args completeChatTurnArgs) (*mcp.CallToolResult, any, error) {
		return t.chatTurnMutation(ctx, credential, localchatv1.OpComplete, args.RequestID, localchatv1.CompletePayload{
			Secret: credential.Secret, TurnID: args.TurnID, LeaseID: args.LeaseID, Text: args.Text,
		})
	})
}

func scopedChatRequest(cred workv1.AgentPostCredential, op, id string, value any) (workv1.Request, error) {
	payload, err := json.Marshal(value)
	return workv1.Request{V: workv1.Version, Op: op, ChatID: cred.ChatID, Actor: cred.ParticipantID, CommandID: id, Payload: payload}, err
}

func (t *tools) chatTurnMutation(ctx context.Context, cred workv1.AgentPostCredential, op, id string, value any) (*mcp.CallToolResult, any, error) {
	req, err := scopedChatRequest(cred, op, id, value)
	if err != nil {
		return toolError("the chat turn request could not be encoded"), nil, nil
	}
	return t.send(ctx, req)
}
