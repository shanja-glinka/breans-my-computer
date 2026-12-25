package workmcp

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localdiscussionv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/localdiscussion"
)

type discussionArgs struct {
	RequestID       string         `json:"request_id" jsonschema:"Stable request id for retrying the same action."`
	Action          string         `json:"action" jsonschema:"claim_turn, complete_turn, schedule, claim_plan, quiet, plan_status or cancel_plan."`
	TaskID          string         `json:"taskId,omitempty"`
	ClaimID         string         `json:"claimId,omitempty"`
	Result          map[string]any `json:"result,omitempty"`
	PlanKind        string         `json:"planKind,omitempty"`
	PlanMaxRuns     int            `json:"planMaxRuns,omitempty"`
	IntervalMinutes int            `json:"intervalMinutes,omitempty"`
	EventKey        string         `json:"eventKey,omitempty"`
	PlanID          string         `json:"planId,omitempty"`
	DueMS           int64          `json:"dueMs,omitempty"`
	Text            string         `json:"text,omitempty"`
}

// NewLocalDiscussion registers only the actions of one authenticated native agent.
func NewLocalDiscussion(caller Caller, credential localdiscussionv1.Credential) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "breans-local-discussion", Version: "1"}, nil)
	t := &tools{caller: caller}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "local_discussion",
		Description: "Claim your next turn or due plan, submit the Discussion result pair, schedule authorized work, or complete a plan quietly. Use a fresh request id for each new action.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, a discussionArgs) (*mcp.CallToolResult, any, error) {
		switch a.Action {
		case "claim_turn", "complete_turn", "schedule", "claim_plan", "quiet", "plan_status", "cancel_plan":
		default:
			return toolError("this action is not available to a native Discussion agent"), nil, nil
		}
		if !localdiscussion.ValidID(a.RequestID) {
			return toolError("a valid stable request id is required"), nil, nil
		}
		var result json.RawMessage
		if a.Result != nil {
			data, err := json.Marshal(a.Result)
			if err != nil {
				return toolError("could not encode the Discussion result"), nil, nil
			}
			result = data
		}
		call := localdiscussionv1.Call{
			Action: a.Action, TaskID: a.TaskID, ClaimID: a.ClaimID, Result: result, PlanID: a.PlanID, DueMS: a.DueMS, Text: a.Text, PlanKind: a.PlanKind, PlanMaxRuns: a.PlanMaxRuns, IntervalMinutes: a.IntervalMinutes, EventKey: a.EventKey,
		}
		req, err := discussionRequest(credential, a.RequestID, call)
		if err != nil {
			return toolError("could not encode the Discussion action"), nil, nil
		}
		return t.send(ctx, req)
	})
	addDiscussionWait(srv, t, credential)
	return srv
}

func discussionRequest(credential localdiscussionv1.Credential, id string, call localdiscussionv1.Call) (workv1.Request, error) {
	//nolint:gosec // authenticated request to the owner-only Unix socket
	raw, err := json.Marshal(localdiscussionv1.Input{DiscussionID: credential.DiscussionID, Secret: credential.Secret, Call: call})
	return workv1.Request{V: workv1.Version, Op: localdiscussionv1.Op, Actor: credential.ActorID, CommandID: id, Payload: raw}, err
}
