package workmcp

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

type claimArgs struct {
	ItemID           string `json:"item_id" jsonschema:"ready task assigned to this agent"`
	ExpectedRevision int64  `json:"expected_revision" jsonschema:"task revision reported by work_agent_ready"`
	CommandID        string `json:"command_id,omitempty" jsonschema:"reuse the id and arguments to recover this claim"`
}

type localSubmitArgs struct {
	ExecutionRequestID string   `json:"execution_request_id" jsonschema:"execution request of this agent's claim"`
	Text               string   `json:"text" jsonschema:"completed result text"`
	Evidence           []string `json:"evidence,omitempty" jsonschema:"evidence supporting the result"`
	CommandID          string   `json:"command_id,omitempty" jsonschema:"reuse the id and arguments if the outcome is uncertain"`
}

type localReviewArgs struct {
	ExecutionRequestID string `json:"execution_request_id" jsonschema:"execution request of this agent's review claim"`
	Verdict            string `json:"verdict" jsonschema:"approved or changes_requested"`
	Remarks            string `json:"remarks,omitempty" jsonschema:"required when requesting changes"`
	CommandID          string `json:"command_id,omitempty" jsonschema:"stable id, reused when recovering the outcome of this verdict"`
}

type localEndArgs struct {
	ExecutionRequestID string `json:"execution_request_id" jsonschema:"execution request of this agent's claim"`
	Outcome            string `json:"outcome" jsonschema:"failed for known failure, unknown_effect when uncertain, or stopped to confirm an owner stop"`
	Reason             string `json:"reason,omitempty" jsonschema:"reason for a failure or unknown outcome"`
	CommandID          string `json:"command_id,omitempty" jsonschema:"reuse the id and arguments if the outcome is uncertain"`
}

func addLocalExecutor(srv *mcp.Server, t *tools, cred workv1.AgentPostCredential) {
	addLocalReadyWait(srv, t, cred)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "work_agent_ready",
		Description: "Read IDs and revisions of this agent's ready local Work tasks. Start each fresh polling pass without a cursor, since an older task may have become ready again.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args coordinationArgs) (*mcp.CallToolResult, any, error) {
		req, err := localReadyRequest(cred, args)
		if err != nil {
			return toolError("the ready request could not be encoded"), nil, nil
		}
		return t.read(ctx, req)
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "work_agent_claim",
		Description: "Claim one of your ready tasks at its current revision. A current claim carries its frozen context. Replaying a claim returns its original status. If it was not acquired, read the current revision and use a new command ID to try again.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args claimArgs) (*mcp.CallToolResult, any, error) {
		return t.agentMutation(ctx, cred, workv1.OpAgentClaim, args.CommandID, workv1.AgentClaimPayload{
			Secret: cred.Secret, ItemID: args.ItemID, ExpectedRevision: args.ExpectedRevision,
		})
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "work_agent_submit",
		Description: "Submit the result of your claimed task. Work retains its ordinary review and result acceptance rules.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args localSubmitArgs) (*mcp.CallToolResult, any, error) {
		return t.agentMutation(ctx, cred, workv1.OpAgentSubmit, args.CommandID, workv1.AgentSubmitPayload{
			Secret: cred.Secret, ExecutionRequestID: args.ExecutionRequestID, Text: args.Text, Evidence: args.Evidence,
		})
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "work_agent_review",
		Description: "Deliver the verdict of your own review claim. Approval makes the result available for owner acceptance. Requesting changes requires remarks.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args localReviewArgs) (*mcp.CallToolResult, any, error) {
		return t.agentMutation(ctx, cred, workv1.OpAgentReview, args.CommandID, workv1.AgentReviewPayload{
			Secret: cred.Secret, ExecutionRequestID: args.ExecutionRequestID, Verdict: args.Verdict, Remarks: args.Remarks,
		})
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "work_agent_end",
		Description: "Report your claim's known failure, unknown effect or confirmation that you stopped when requested.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args localEndArgs) (*mcp.CallToolResult, any, error) {
		return t.agentMutation(ctx, cred, workv1.OpAgentEnd, args.CommandID, workv1.AgentEndPayload{
			Secret: cred.Secret, ExecutionRequestID: args.ExecutionRequestID, Outcome: args.Outcome, Reason: args.Reason,
		})
	})
}

func localReadyRequest(cred workv1.AgentPostCredential, args coordinationArgs) (workv1.Request, error) {
	payload, err := json.Marshal(workv1.AgentCoordinationPayload{Secret: cred.Secret, After: args.After, Limit: args.Limit}) //nolint:gosec // the credential goes only to the owner's local socket
	return workv1.Request{V: workv1.Version, Op: workv1.OpAgentReady, WorkID: cred.WorkID, Actor: cred.ParticipantID, Payload: payload}, err
}
