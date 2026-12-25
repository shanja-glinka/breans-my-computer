package productmcp

import (
	"context"
	"net/http"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
)

func TestWorkPortfolioMCPDeliversTheAuthorizedPageAsData(t *testing.T) {
	t.Parallel()
	const data = `{"projects":[{"title":"Alpha"},{"title":"Beta"}],"nextCursor":"next","incomplete":false}`
	calls := make(chan producttools.Call, 1)
	session, err := (Factory{}).StartWork(t.Context(), "", "", func(_ context.Context, c producttools.Call) (producttools.Result, error) {
		calls <- c
		return producttools.Result{Data: []byte(data), MIME: "application/json", Status: "full"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "private-portfolio-fixture", Version: "1"}, nil)
	transport := &mcp.StreamableClientTransport{Endpoint: session.Address(), HTTPClient: &http.Client{Transport: bearerTransport{token: session.Token()}}, DisableStandaloneSSE: true}
	connected, err := client.Connect(t.Context(), transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connected.Close() })
	out, err := connected.CallTool(t.Context(), &mcp.CallToolParams{
		Name:      producttools.OpWorkPortfolio,
		Arguments: map[string]any{"taskId": "task", "scopeDigest": "source", "cursor": "previous"},
	})
	if err != nil || out.IsError || len(out.Content) != 2 {
		t.Fatalf("the active assistant's MCP read failed: %+v %v", out, err)
	}
	text, ok := out.Content[1].(*mcp.TextContent)
	if !ok || text.Text != data {
		t.Fatalf("the response lost its bounded data: %+v", out.Content)
	}
	select {
	case call := <-calls:
		if call.CallID == "" || call.WorkTaskID != "task" || call.WorkScopeDigest != "source" || call.PortfolioCursor != "previous" || call.Operation != producttools.OpWorkPortfolio {
			t.Fatalf("MCP expanded or dropped the selection: %+v", call)
		}
	default:
		t.Fatal("the request did not reach the protected session reader")
	}
}
