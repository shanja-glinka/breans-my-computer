package workmcp

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localdiscussionv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/localdiscussion"
)

type discussionWaitArgs struct {
	Kind      string `json:"kind" jsonschema:"Wait for a regular Discussion turn (turn) or a scheduled run (plan)."`
	RequestID string `json:"request_id" jsonschema:"Stable request id for the claim. Retry with this id to restore a lease after an uncertain answer."`
	TimeoutMS int    `json:"timeout_ms" jsonschema:"Maximum waiting time in milliseconds, from 1 through 300000."`
}

type discussionWaitTimeout struct {
	Status    string `json:"status"`
	Kind      string `json:"kind"`
	RequestID string `json:"request_id"`
	TimeoutMS int    `json:"timeout_ms"`
	Retryable bool   `json:"retryable"`
}

func addDiscussionWait(srv *mcp.Server, t *tools, credential localdiscussionv1.Credential) {
	var waiting atomic.Bool
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "local_discussion_wait",
		Description: "Wait for and claim one addressed turn or due plan for this agent. One standby request per MCP server.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args discussionWaitArgs) (*mcp.CallToolResult, any, error) {
		if (args.Kind != "turn" && args.Kind != "plan") || !localdiscussion.ValidID(args.RequestID) || args.TimeoutMS < 1 || args.TimeoutMS > maxResultWaitMS {
			return toolError("a valid request id, turn or plan kind, and timeout_ms between 1 and 300000 are required"), nil, nil
		}
		if !waiting.CompareAndSwap(false, true) {
			return toolError("this client already has a Discussion standby request"), nil, nil
		}
		defer waiting.Store(false)
		req, err := discussionRequest(credential, args.RequestID, localdiscussionv1.Call{Action: "claim_" + args.Kind})
		if err != nil {
			return toolError("could not encode the Discussion claim"), nil, nil
		}
		return t.waitDiscussion(ctx, req, args)
	})
}

func (t *tools) waitDiscussion(ctx context.Context, req workv1.Request, args discussionWaitArgs) (*mcp.CallToolResult, any, error) {
	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(args.TimeoutMS)*time.Millisecond)
	defer cancel()
	tick := time.NewTicker(localReadyPollInterval)
	defer tick.Stop()
	for waitCtx.Err() == nil {
		// Every poll applies a short, separately authenticated claim transaction under the original request id.
		resp, err := t.caller.Do(waitCtx, req)
		if err != nil {
			if waitCtx.Err() != nil {
				break
			}
			return resultOf(commandResult{CommandID: req.CommandID, Failure: unreachableCommand}, true), nil, nil
		}
		if resp.Error != nil {
			return resultOf(commandResult{CommandID: req.CommandID, Answer: &resp}, true), nil, nil
		}
		if resp.LocalDiscussion == nil {
			return toolError("the work core returned no Discussion claim"), nil, nil
		}
		if resp.LocalDiscussion.Status != "idle" {
			return resultOf(commandResult{CommandID: req.CommandID, Answer: &resp}, false), nil, nil
		}
		select {
		case <-waitCtx.Done():
		case <-tick.C:
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	out := discussionWaitTimeout{Status: "timeout", Kind: args.Kind, RequestID: args.RequestID, TimeoutMS: args.TimeoutMS, Retryable: true}
	raw, err := json.Marshal(out)
	if err != nil {
		return toolError("the Discussion timeout could not be encoded"), nil, nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}, StructuredContent: out}, nil, nil
}
