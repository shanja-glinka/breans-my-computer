package modelapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func discoveryEndpoint(t *testing.T, token string, tools []string, ready func(context.Context), closed *atomic.Int32) string {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	for _, name := range tools {
		server.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			t.Error("discovery executed a tool")
			return nil, errTools
		})
	}
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	var first sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("wrong endpoint credentials")
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		first.Do(func() { ready(r.Context()) })
		if r.Method == http.MethodDelete {
			closed.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/mcp"
}

func TestToolDiscoveryOverlapsWithoutMixingSessions(t *testing.T) {
	var closed, arrived atomic.Int32
	both := make(chan struct{})
	wait := func(ctx context.Context) {
		if arrived.Add(1) == 2 {
			close(both)
		}
		select {
		case <-ctx.Done():
		case <-both:
		case <-time.After(5 * time.Second):
			t.Error("sequential discovery")
		}
	}
	product := discoveryEndpoint(t, "product", []string{"list_resources", "read_message", "read_attachment", "ignored"}, wait, &closed)
	helper := discoveryEndpoint(t, "helper", []string{"computer_help"}, wait, &closed)
	set, err := openTools(t.Context(), ports.Turn{Tools: producttools.Catalog, MCPAddress: product, MCPToken: "product", ComputerHelpAddress: helper, ComputerHelpToken: "helper"}, true)
	if err != nil {
		t.Fatal(err)
	}
	set.close()
	if len(set.defs) != 4 || set.defs["computer_help"].session == set.defs["read_message"].session || set.defs["computer_help"].images || !set.defs["read_message"].images || closed.Load() != 2 {
		t.Fatalf("definitions %v, closed %d", set.definitions(), closed.Load())
	}
}

func TestDiscoveryConflictClosesAllSessions(t *testing.T) {
	var closed atomic.Int32
	open := func(token string) string {
		return discoveryEndpoint(t, token, []string{producttools.OpRichCheck}, func(context.Context) {}, &closed)
	}
	set := &toolSet{transport: &http.Transport{}, defs: make(map[string]toolDefinition)}
	err := set.discover(t.Context(), []toolEndpoint{
		{address: open("first"), token: "first", required: []string{producttools.OpRichCheck}},
		{address: open("second"), token: "second", required: []string{producttools.OpRichCheck}},
	})
	set.close()
	if !errors.Is(err, errTools) || closed.Load() != 2 {
		t.Fatalf("duplicate: %v, closed %d", err, closed.Load())
	}
}
