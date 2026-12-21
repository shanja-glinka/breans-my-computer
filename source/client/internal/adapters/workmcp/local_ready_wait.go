package workmcp

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

const localReadyPollInterval = 250 * time.Millisecond

type waitLocalReadyArgs struct {
	TimeoutMS int `json:"timeout_ms" jsonschema:"maximum time to wait in milliseconds, from 1 to 300000"`
}

type localReadyTimeout struct {
	Status    string `json:"status"`
	Retryable bool   `json:"retryable"`
	TimeoutMS int    `json:"timeout_ms"`
}

func addLocalReadyWait(srv *mcp.Server, t *tools, credential workv1.AgentPostCredential) {
	var waiting atomic.Bool
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "work_agent_wait_ready",
		Description: "Hold one bounded wait for this agent's next ready local Work task. Ready IDs are returned without claiming them. After a retryable timeout, call again.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args waitLocalReadyArgs) (*mcp.CallToolResult, any, error) {
		if args.TimeoutMS < 1 || args.TimeoutMS > maxResultWaitMS {
			return toolError("timeout_ms must be between 1 and 300000"), nil, nil
		}
		if !waiting.CompareAndSwap(false, true) {
			return toolError("this client already has a ready wait"), nil, nil
		}
		defer waiting.Store(false)
		req, err := localReadyRequest(credential, coordinationArgs{})
		if err != nil {
			return toolError("the ready wait request could not be encoded"), nil, nil
		}
		return t.waitReady(ctx, req, args.TimeoutMS, func(resp workv1.Response) (bool, bool) {
			return resp.AgentReady != nil, resp.AgentReady != nil && len(resp.AgentReady.Items) > 0
		})
	})
}

// waitReady keeps the MCP request open using the caller's existing authenticated readiness read.
func (t *tools) waitReady(ctx context.Context, req workv1.Request, timeoutMS int, ready func(workv1.Response) (page, hasItems bool)) (*mcp.CallToolResult, any, error) {
	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMS)*time.Millisecond)
	defer cancel()
	ticker := time.NewTicker(localReadyPollInterval)
	defer ticker.Stop()
	for waitCtx.Err() == nil {
		resp, err := t.caller.Do(waitCtx, req)
		if err != nil {
			if waitCtx.Err() != nil {
				break
			}
			return toolError(unreachableRead), nil, nil
		}
		if resp.Error != nil {
			return responseResult(resp)
		}
		page, hasItems := ready(resp)
		if !page {
			return toolError("the work core returned no ready page"), nil, nil
		}
		if hasItems {
			return responseResult(resp)
		}
		select {
		case <-waitCtx.Done():
		case <-ticker.C:
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	out := localReadyTimeout{Status: "timeout", Retryable: true, TimeoutMS: timeoutMS}
	raw, err := json.Marshal(out)
	if err != nil {
		return toolError("the ready timeout could not be encoded"), nil, nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}, StructuredContent: out}, nil, nil
}
