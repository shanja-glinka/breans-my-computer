package workmcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localchatv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

type chatPlanArgs struct {
	Action          string `json:"action" jsonschema:"create, update, list, get, pause, resume or stop"`
	PlanID          string `json:"plan_id,omitempty" jsonschema:"stable id of the agent's schedule"`
	ExpectedVersion int64  `json:"expected_version,omitempty" jsonschema:"current plan version for update, pause, resume or stop"`
	Kind            string `json:"kind,omitempty" jsonschema:"once, repeat or event for create or update"`
	Text            string `json:"text,omitempty" jsonschema:"goal of the future turn"`
	ReplyToAgent    string `json:"reply_to_agent,omitempty" jsonschema:"optional fixed allowed recipient of a reply"`
	EventKey        string `json:"event_key,omitempty" jsonschema:"the named event that may activate an event plan"`
	RunAt           string `json:"run_at,omitempty" jsonschema:"first due time as RFC3339 with milliseconds or less"`
	IntervalMinutes int    `json:"interval_minutes,omitempty" jsonschema:"interval of at least fifteen minutes for recurring turns"`
	CommandID       string `json:"command_id,omitempty" jsonschema:"stable id for any mutation"`
}

func addLocalChatPlans(srv *mcp.Server, t *tools, credential workv1.AgentPostCredential) {
	if !credential.ScheduleChatOwn {
		return
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "chat_agent_plan",
		Description: "Create, inspect or control this agent's own one-time, repeating or event-triggered Chat schedule. A due plan creates one ready self-turn.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args chatPlanArgs) (*mcp.CallToolResult, any, error) {
		p := localchatv1.PlanPayload{
			Secret: credential.Secret, Action: args.Action, PlanID: args.PlanID, ExpectedVersion: args.ExpectedVersion,
			Kind: args.Kind, Text: args.Text, ReplyToAgent: args.ReplyToAgent, EventKey: args.EventKey, RunAt: args.RunAt, IntervalMinutes: args.IntervalMinutes,
		}
		if args.Action == "list" || args.Action == "get" {
			req, err := scopedChatRequest(credential, localchatv1.OpPlan, args.CommandID, p)
			if err != nil {
				return toolError("the chat plan query could not be encoded"), nil, nil
			}
			return t.read(ctx, req)
		}
		id, err := t.commandID(args.CommandID)
		if err != nil {
			return toolError("the chat plan command id could not be generated"), nil, nil
		}
		return t.chatTurnMutation(ctx, credential, localchatv1.OpPlan, id, p)
	})
}
