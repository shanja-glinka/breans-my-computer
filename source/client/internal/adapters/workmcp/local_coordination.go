package workmcp

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

type coordinationArgs struct {
	After int64 `json:"after_seq,omitempty" jsonschema:"exclusive sequence from the previous page"`
	Limit int   `json:"limit,omitempty" jsonschema:"number of tasks, 1 to 20"`
}

type localAssignArgs struct {
	ItemID           string `json:"item_id" jsonschema:"task id from work_agent_coordination"`
	AssigneeID       string `json:"assignee_id" jsonschema:"team agent that holds the item's current role"`
	ExpectedRevision int64  `json:"expected_revision" jsonschema:"current revision of the task"`
	CommandID        string `json:"command_id,omitempty" jsonschema:"stable id; retry with the same id and arguments"`
}

type localDelegateArgs struct {
	ParentID         string `json:"parent_id" jsonschema:"task assigned to the cooperator"`
	TargetID         string `json:"target_id" jsonschema:"another team agent that takes the part"`
	ExpectedRevision int64  `json:"expected_revision" jsonschema:"current revision of the parent task"`
	Goal             string `json:"goal" jsonschema:"goal of the delegated part"`
	Role             string `json:"role,omitempty" jsonschema:"role of the part among the target agent's roles"`
	CommandID        string `json:"command_id,omitempty" jsonschema:"stable id; retry with the same id and arguments"`
}

func addLocalCoordination(srv *mcp.Server, t *tools, cred workv1.AgentPostCredential) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "work_agent_coordination",
		Description: "Read tasks visible to this Work's explicitly selected local cooperator and their current revisions.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args coordinationArgs) (*mcp.CallToolResult, any, error) {
		payload, err := json.Marshal(workv1.AgentCoordinationPayload{Secret: cred.Secret, After: args.After, Limit: args.Limit}) //nolint:gosec // the credential goes only to the local socket, outside MCP input and output
		if err != nil {
			return toolError("the coordination request could not be encoded"), nil, nil
		}
		return t.read(ctx, workv1.Request{Op: workv1.OpAgentCoordination, WorkID: cred.WorkID, Actor: cred.ParticipantID, Payload: payload})
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "work_agent_assign",
		Description: "Reassign an eligible task while preserving its role and other Work assignment constraints.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args localAssignArgs) (*mcp.CallToolResult, any, error) {
		return t.agentMutation(ctx, cred, workv1.OpAgentAssign, args.CommandID, workv1.AgentAssignPayload{
			Secret: cred.Secret, ItemID: args.ItemID, AssigneeID: args.AssigneeID, ExpectedRevision: args.ExpectedRevision,
		})
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "work_agent_delegate",
		Description: "Delegate a part of your Work task to one other ordinary team agent.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args localDelegateArgs) (*mcp.CallToolResult, any, error) {
		return t.agentMutation(ctx, cred, workv1.OpAgentDelegate, args.CommandID, workv1.AgentDelegatePayload{
			Secret: cred.Secret, ParentID: args.ParentID, TargetID: args.TargetID, ExpectedRevision: args.ExpectedRevision, Goal: args.Goal, Role: args.Role,
		})
	})
}

func (t *tools) agentMutation(ctx context.Context, cred workv1.AgentPostCredential, op, commandID string, args any) (*mcp.CallToolResult, any, error) {
	id, err := t.commandID(commandID)
	if err != nil {
		return resultOf(commandResult{Failure: "the command id could not be generated"}, true), nil, nil
	}
	payload, err := json.Marshal(args)
	if err != nil {
		return resultOf(commandResult{CommandID: id, Failure: "the agent command could not be encoded"}, true), nil, nil
	}
	return t.send(ctx, workv1.Request{Op: op, WorkID: cred.WorkID, Actor: cred.ParticipantID, CommandID: id, Payload: payload})
}
