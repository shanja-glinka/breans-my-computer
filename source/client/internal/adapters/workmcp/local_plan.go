package workmcp

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

type localPlanArgs struct {
	Action          string `json:"action" jsonschema:"list, get, create, update, pause, resume, or stop"`
	PlanID          string `json:"plan_id,omitempty" jsonschema:"stable plan id; omit for list"`
	CommandID       string `json:"command_id,omitempty" jsonschema:"stable command id for mutations and exact retries; omit for reads"`
	Kind            string `json:"kind,omitempty" jsonschema:"for create or update: once, repeat, or event"`
	Text            string `json:"text,omitempty" jsonschema:"on create or update, the goal you want present in your future task"`
	RunAt           string `json:"run_at,omitempty" jsonschema:"future RFC3339 timestamp for a once or repeat plan, at millisecond precision"`
	IntervalMinutes int    `json:"interval_minutes,omitempty" jsonschema:"repeat interval in minutes, minimum 15"`
	EventKey        string `json:"event_key,omitempty" jsonschema:"an owner-emitted local event key, only for event plans"`
	ExpectedVersion int64  `json:"expected_version,omitempty" jsonschema:"version from list or get, required for update, pause, resume, and stop"`
}

func addLocalPlans(srv *mcp.Server, t *tools, credential workv1.AgentPostCredential) {
	if !credential.ScheduleOwn {
		return
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "work_agent_plan",
		Description: "Schedule a future task for yourself in this local Work, by time or an owner-emitted named event. A due plan puts a task in your ready queue. List active and paused plans, get one plan by id, or update, pause, resume or stop it using the current version. Use your own stable command id when you may need to retry a mutation.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a localPlanArgs) (*mcp.CallToolResult, any, error) {
		id := a.CommandID
		if a.Action != "list" && a.Action != "get" {
			var err error
			id, err = t.commandID(id)
			if err != nil {
				return toolError("the plan command id could not be generated"), nil, nil
			}
		}
		raw, err := json.Marshal(workv1.LocalPlanPayload{ //nolint:gosec // the credential goes only to the owner's socket
			Secret: credential.Secret, Action: a.Action, PlanID: a.PlanID, Kind: a.Kind, Text: a.Text,
			RunAt: a.RunAt, IntervalMinutes: a.IntervalMinutes, EventKey: a.EventKey, ExpectedVersion: a.ExpectedVersion,
		})
		if err != nil {
			return toolError("the plan request could not be encoded"), nil, nil
		}
		return t.read(ctx, workv1.Request{Op: workv1.OpAgentPlan, WorkID: credential.WorkID, Actor: credential.ParticipantID, CommandID: id, Payload: raw})
	})
}
