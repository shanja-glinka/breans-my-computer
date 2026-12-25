package workmcp

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

type localAgentArgs struct {
	Name         string `json:"name" jsonschema:"name of the local agent"`
	Instructions string `json:"instructions,omitempty" jsonschema:"instructions kept with the local definition"`
	CommandID    string `json:"command_id,omitempty" jsonschema:"stable id; retry with the same id and arguments"`
}

type localWorkArgs struct {
	AgentIDs       []string `json:"agent_ids" jsonschema:"local agent ids created by this scope"`
	Representative string   `json:"representative_agent_id" jsonschema:"one of the listed agents, speaking for the team"`
	CommandID      string   `json:"command_id,omitempty" jsonschema:"stable id; retry with the same id and arguments"`
}

type localInviteArgs struct {
	WorkID           string `json:"target_work_id" jsonschema:"id of a local Work created by this scope"`
	AgentID          string `json:"agent_id" jsonschema:"local agent definition created by this scope"`
	ExpectedRevision string `json:"expected_config_revision" jsonschema:"current configuration revision of the target Work"`
	CommandID        string `json:"command_id,omitempty" jsonschema:"stable id; retry with the same id and arguments"`
}

func addLocalFactory(srv *mcp.Server, t *tools, cred workv1.AgentPostCredential) {
	if cred.ReadOwnProfile {
		mcp.AddTool(srv, &mcp.Tool{
			Name:        "work_agent_profile",
			Description: "Read the name and instructions of this agent's own persisted local definition.",
		}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			payload, err := json.Marshal(workv1.AgentOwnProfilePayload{Secret: cred.Secret}) //nolint:gosec // the credential goes only to the owner's local socket
			if err != nil {
				return toolError("the own profile request could not be encoded"), nil, nil
			}
			return t.read(ctx, workv1.Request{Op: workv1.OpAgentOwnProfile, WorkID: cred.WorkID, Actor: cred.ParticipantID, Payload: payload})
		})
	}
	if cred.CreateAgents {
		mcp.AddTool(srv, &mcp.Tool{
			Name:        "work_agent_create",
			Description: "Define a new local agent within the owner's creation budget. The definition grants no permissions and starts no execution.",
		}, func(ctx context.Context, _ *mcp.CallToolRequest, args localAgentArgs) (*mcp.CallToolResult, any, error) {
			return t.agentMutation(ctx, cred, workv1.OpAgentCreateLocal, args.CommandID, workv1.AgentCreateLocalPayload{
				Secret: cred.Secret, Name: args.Name, Instructions: args.Instructions,
			})
		})
	}
	if cred.CreateWorks {
		mcp.AddTool(srv, &mcp.Tool{
			Name:        "work_agent_create_work",
			Description: "Create a local-only Work from agents created by this scope. Part of the owner's finite creation budget.",
		}, func(ctx context.Context, _ *mcp.CallToolRequest, args localWorkArgs) (*mcp.CallToolResult, any, error) {
			return t.agentMutation(ctx, cred, workv1.OpAgentCreateWork, args.CommandID, workv1.AgentCreateWorkPayload{
				Secret: cred.Secret, AgentIDs: args.AgentIDs, Representative: args.Representative,
			})
		})
	}
	if cred.InviteAgents {
		mcp.AddTool(srv, &mcp.Tool{
			Name:        "work_agent_invite",
			Description: "Add one local definition to a Work created by this scope, with the owner's explicit invitation grant. The existing roster is retained and the added member receives no credential.",
		}, func(ctx context.Context, _ *mcp.CallToolRequest, args localInviteArgs) (*mcp.CallToolResult, any, error) {
			return t.agentMutation(ctx, cred, workv1.OpAgentInvite, args.CommandID, workv1.AgentInvitePayload{
				Secret: cred.Secret, WorkID: args.WorkID, AgentID: args.AgentID, ExpectedRevision: args.ExpectedRevision,
			})
		})
	}
}
