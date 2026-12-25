package workmcp

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

// fakeCaller records the requests and answers with a fixed response.
type fakeCaller struct {
	mu     sync.Mutex
	reqs   []workv1.Request
	answer workv1.Response
	err    error
}

func (f *fakeCaller) Do(_ context.Context, req workv1.Request) (workv1.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, req)
	return f.answer, f.err
}

func (f *fakeCaller) sent() []workv1.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]workv1.Request(nil), f.reqs...)
}

// fakeIDs returns one fixed command id.
type fakeIDs struct{}

func (fakeIDs) NewID() (string, error) {
	return "generated-id", nil
}

// connect joins a client session to srv over the in-memory transport. The server connects first, as the
// transport requires.
func connect(t *testing.T, srv *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("connect server: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("connect client: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// text returns the text of the first content of a tool result.
func text(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) == 0 {
		t.Fatal("tool result has no content")
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("tool content is %T, not text", res.Content[0])
	}
	return tc.Text
}

func TestToolListAndStateCallReachTheCaller(t *testing.T) {
	caller := &fakeCaller{answer: workv1.Response{State: &workv1.State{Work: workv1.WorkConfig{ID: "w1"}, NextSeq: 1}}}
	cs := connect(t, New(caller, fakeIDs{}))
	ctx := context.Background()

	listed, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range listed.Tools {
		names[tool.Name] = true
	}
	if len(names) != 12 {
		t.Fatalf("tools: %v", names)
	}
	for _, want := range []string{"work_register", "work_rebind", "work_command", "work_state", "work_messages", "work_message", "work_item", "work_question", "work_result", "work_wait_result", "work_history", "work_list"} {
		if !names[want] {
			t.Fatalf("tool %s is missing", want)
		}
	}

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "work_state", Arguments: map[string]any{"work_id": "w1"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("state call failed: %s", text(t, res))
	}
	if !strings.Contains(text(t, res), `"next_seq":1`) {
		t.Fatalf("state text: %s", text(t, res))
	}
	sent := caller.sent()
	if len(sent) != 1 || sent[0].Op != workv1.OpLoad || sent[0].WorkID != "w1" || sent[0].V != workv1.Version {
		t.Fatalf("sent requests: %+v", sent)
	}
}

func TestCommandRefusesNonCommandOpsAndSendsTheGeneratedCommandID(t *testing.T) {
	caller := &fakeCaller{answer: workv1.Response{Error: &workv1.Error{Code: "stale_revision", Message: "work: stale revision"}}}
	cs := connect(t, New(caller, fakeIDs{}))
	ctx := context.Background()

	for _, op := range []string{"explode", workv1.OpLoad, workv1.OpWorks, workv1.OpRegisterWork} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "work_command", Arguments: map[string]any{"work_id": "w1", "op": op, "actor": "owner"}})
		if err != nil {
			t.Fatal(err)
		}
		if !res.IsError {
			t.Fatalf("op %q was not refused", op)
		}
	}
	if n := len(caller.sent()); n != 0 {
		t.Fatalf("refused ops reached the caller %d times", n)
	}

	refused, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "work_command", Arguments: map[string]any{
		"work_id": "w1", "op": workv1.OpAssign, "actor": "owner",
		"payload": map[string]any{"item_id": "i1", "assignee_id": "alice", "expected_revision": 3},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !refused.IsError {
		t.Fatalf("a refused answer was not a tool error: %s", text(t, refused))
	}
	sent := caller.sent()
	if len(sent) != 1 || sent[0].CommandID != "generated-id" || sent[0].Op != workv1.OpAssign || sent[0].Actor != "owner" {
		t.Fatalf("sent requests: %+v", sent)
	}
}

// TestHistoryToolPassesTheArgumentsThrough checks that the work_history tool sends the history operation with the work,
// the item, the list, the cursor and the limit it was given, and returns the page of the work core.
func TestHistoryToolPassesTheArgumentsThrough(t *testing.T) {
	caller := &fakeCaller{answer: workv1.Response{History: &workv1.HistoryPage{Kind: workv1.HistoryAttempts, ItemID: "i1", NextAfter: "e5"}}}
	cs := connect(t, New(caller, fakeIDs{}))

	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "work_history", Arguments: map[string]any{
		"work_id": "w1", "item_id": "i1", "kind": "attempts", "after": "e3", "limit": 2,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("history call failed: %s", text(t, res))
	}
	if !strings.Contains(text(t, res), `"next_after":"e5"`) {
		t.Fatalf("history text: %s", text(t, res))
	}
	sent := caller.sent()
	if len(sent) != 1 || sent[0].Op != workv1.OpHistory || sent[0].WorkID != "w1" || sent[0].V != workv1.Version {
		t.Fatalf("sent requests: %+v", sent)
	}
	var payload map[string]any
	if err := json.Unmarshal(sent[0].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["item_id"] != "i1" || payload["kind"] != "attempts" || payload["after"] != "e3" || payload["limit"] != float64(2) {
		t.Fatalf("payload: %v", payload)
	}
}
