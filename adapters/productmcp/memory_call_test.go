package productmcp

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
)

// Review F25: a record_memory call is named by what it asks, so a retry after a lost answer reaches the origin under the same CallID
// (and is answered from its receipt); other operations are other calls, and a read keeps a fresh name each time.
func TestARecordMemoryRetryKeepsItsCallID(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var calls []producttools.Call
	session, err := (Factory{}).StartWork(ctx, "", "", func(_ context.Context, c producttools.Call) (producttools.Result, error) {
		calls = append(calls, c)
		return producttools.Result{}, nil
	})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = session.Close()
	})
	requestCtx, requestCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer requestCancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "memory-retry-fixture", Version: "1"}, nil)
	cs, err := client.Connect(requestCtx, &mcp.StreamableClientTransport{
		Endpoint: session.Address(), HTTPClient: &http.Client{Transport: bearerTransport{token: session.Token()}}, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	record := func(text string) {
		t.Helper()
		args := map[string]any{"taskId": "task-1", "scopeDigest": "sha256:scope", "operations": []map[string]any{{"op": "add", "text": text, "sourcePosition": 3}}}
		if _, err := cs.CallTool(requestCtx, &mcp.CallToolParams{Name: producttools.OpRecordMemory, Arguments: args}); err != nil {
			t.Fatal(err)
		}
	}
	read := func() {
		t.Helper()
		args := map[string]any{"taskId": "task-1", "scopeDigest": "sha256:scope", "messageId": "m-1", "revision": 1}
		if _, err := cs.CallTool(requestCtx, &mcp.CallToolParams{Name: "read_message", Arguments: args}); err != nil {
			t.Fatal(err)
		}
	}
	record("short answers")
	record("short answers")
	record("long answers")
	record("short answers")
	read()
	read()
	if len(calls) != 6 {
		t.Fatalf("six calls reached the origin: %d", len(calls))
	}
	if calls[0].CallID == "" || calls[0].CallID != calls[1].CallID || calls[2].CallID == calls[0].CallID {
		t.Fatalf("a retry keeps its name, another write gets another: %q %q %q", calls[0].CallID, calls[1].CallID, calls[2].CallID)
	}
	// Round 2: A, B, A again is a third write, not a retry of the first.
	if calls[3].CallID == calls[0].CallID || calls[3].CallID == calls[2].CallID {
		t.Fatalf("a call that is not a retry of the previous one is a new write: %q", calls[3].CallID)
	}
	if calls[4].CallID == calls[5].CallID || calls[4].CallID == "" {
		t.Fatalf("a read is named afresh: %q %q", calls[4].CallID, calls[5].CallID)
	}
}
