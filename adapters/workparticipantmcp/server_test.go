package workparticipantmcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	coreports "github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	request := r.Clone(r.Context())
	request.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(request)
}

func connect(t *testing.T, callback func(context.Context, ports.WorkParticipantCall) (ports.WorkParticipantResponse, error)) (*mcp.ClientSession, ports.WorkParticipantToolSession) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	server, err := (Factory{}).Start(ctx, callback)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = server.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "work-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.Address(), HTTPClient: &http.Client{Transport: bearerTransport{server.Token()}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session, server
}

func callTool(t *testing.T, session *mcp.ClientSession, name string, args any) (*mcp.CallToolResult, ports.WorkParticipantResponse) {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Content) != 1 {
		t.Fatalf("response contents: %d", len(result.Content))
	}
	var response ports.WorkParticipantResponse
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &response); err != nil {
		t.Fatal(err)
	}
	return result, response
}

func TestAttemptServerExactCatalogStrictArgumentsAndRecovery(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	var last ports.WorkParticipantCall
	session, server := connect(t, func(_ context.Context, call ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
		calls.Add(1)
		last = call
		if call.RequestID == "lost" {
			return ports.WorkParticipantResponse{}, errors.New("lost reply")
		}
		return ports.WorkParticipantResponse{RequestID: call.RequestID, ReceiptID: "receipt#原+1", Status: "pending", Effect: "none"}, nil
	})
	listed, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Additional bool           `json:"additionalProperties"`
			Properties map[string]any `json:"properties"`
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		if schema.Additional {
			t.Fatal("schema admits foreign identity")
		}
		for _, forbidden := range []string{"work_id", "actor_id", "attempt_id", "fence", "host_generation", "execution_request_id"} {
			if _, exists := schema.Properties[forbidden]; exists {
				t.Fatalf("schema exposes %s", forbidden)
			}
		}
	}
	// The catalog is the seven participant skills; rich_check, the check of the look of a message, is offered beside it (D-183 item 5).
	want := append(coreports.WorkParticipantSkillsV1(), "rich_check")
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Fatalf("catalog %v", names)
	}
	for _, args := range []map[string]any{
		{"request_id": "bad", "kind": "items", "work_id": "foreign"},
		{"request_id": "bad", "kind": "items", "Kind": "participants"},
		{"request_id": "bad", "kind": "items", "max_bytes": 1.5},
		{"request_id": "", "kind": "items"},
	} {
		result, response := callTool(t, session, "work_list", args)
		if !result.IsError || response.Status != "refused" || response.Effect != "none" {
			t.Fatalf("invalid args: %+v", response)
		}
	}
	_, response := callTool(t, session, "work_prepare", map[string]any{"request_id": "bad", "action": map[string]any{"action": "submit", "text": "ok", "actor_id": "foreign"}})
	if response.Status != "refused" || calls.Load() != 0 {
		t.Fatal("strict schema forwarded invalid arguments")
	}
	args := map[string]any{"request_id": "read#原+1", "kind": "items", "version": "version#原+1", "cursor": "cursor#原+1"}
	result, response := callTool(t, session, "work_list", args)
	if result.IsError || response.Status != "pending" || response.Effect != "none" || response.RequestID != "read#原+1" {
		t.Fatalf("pending confused with success/refusal: %+v", response)
	}
	var decoded workListArgs
	if err := json.Unmarshal(last.Args, &decoded); err != nil {
		t.Fatal(err)
	}
	if last.RequestID != decoded.RequestID || decoded.Version != "version#原+1" || decoded.Cursor != "cursor#原+1" || decoded.MaxBytes != 0 {
		t.Fatalf("identifiers/default page changed: %+v", decoded)
	}
	first := string(last.Args)
	callTool(t, session, "work_list", args)
	if string(last.Args) != first {
		t.Fatal("replay arguments changed")
	}
	result, response = callTool(t, session, "work_cancel", map[string]any{"request_id": "lost"})
	if !result.IsError || response.Status != "unknown" || response.Effect != "unknown" || response.RequestID != "lost" || !strings.Contains(strings.Join(response.Recovery, " "), "original_request_id=lost") {
		t.Fatalf("unknown lost its recovery: %+v", response)
	}
	callTool(t, session, "work_receipt", map[string]any{"request_id": "recover", "original_request_id": "lost"})
	if !strings.Contains(string(last.Args), `"original_request_id":"lost"`) {
		t.Fatal("lost reply cannot be recovered without receipt id")
	}
	for _, token := range []string{"", "wrong"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.Address(), strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unauthenticated call: %d", resp.StatusCode)
		}
	}
}

func TestAttemptServerBoundsReplaysAndConcurrentReturnedBytes(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	session, _ := connect(t, func(_ context.Context, call ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
		calls.Add(1)
		return ports.WorkParticipantResponse{RequestID: call.RequestID, ReceiptID: "r", Status: "applied", Effect: "none"}, nil
	})
	for range workskillv1.MaxCallsPerAttempt {
		_, response := callTool(t, session, "work_cancel", map[string]any{"request_id": "same-id"})
		if response.Status != "applied" {
			t.Fatalf("early budget: %+v", response)
		}
	}
	_, response := callTool(t, session, "work_cancel", map[string]any{"request_id": "same-id"})
	if response.Code != "transport_budget_exhausted" || calls.Load() != workskillv1.MaxCallsPerAttempt {
		t.Fatalf("replay bypassed call bound: %+v calls=%d", response, calls.Load())
	}
	budget := &invocationBudget{}
	for range maxReturnedToolBytes / maxToolResponseBytes {
		if !budget.Begin() {
			t.Fatal("reservation refused too early")
		}
	}
	if budget.Begin() {
		t.Fatal("concurrent in-flight responses over-reserved lifetime bytes")
	}
	if budget.returned+budget.reserved > maxReturnedToolBytes {
		t.Fatal("lifetime response bound exceeded")
	}
}

func TestAttemptServerCancellationAndRevocation(t *testing.T) {
	t.Parallel()
	entered, done := make(chan struct{}), make(chan struct{})
	session, server := connect(t, func(ctx context.Context, _ ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
		close(entered)
		<-ctx.Done()
		close(done)
		return ports.WorkParticipantResponse{}, ctx.Err()
	})
	callCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		_, _ = session.CallTool(callCtx, &mcp.CallToolParams{Name: "work_cancel", Arguments: map[string]any{"request_id": "cancel"}})
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("callback never entered")
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("callback outlived revoked transport")
	}
	cancel()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("client remained active after close")
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.Address(), strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+server.Token())
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		t.Fatal("revoked server accepted call")
	}
}

func TestPrepareExpectedRevisionsPreserveOpaqueIDsAndRejectUnboundedMaps(t *testing.T) {
	t.Parallel()
	var received workPrepareArgs
	var calls atomic.Int32
	session, _ := connect(t, func(_ context.Context, call ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
		calls.Add(1)
		if err := json.Unmarshal(call.Args, &received); err != nil {
			return ports.WorkParticipantResponse{}, err
		}
		return ports.WorkParticipantResponse{RequestID: call.RequestID, ReceiptID: "r", Status: "pending", Effect: "none"}, nil
	})
	args := map[string]any{"request_id": "assign", "action": map[string]any{"action": "assign", "assignments": []any{map[string]any{"itemId": "task#原+1", "assigneeId": "participant#原+1", "role": nil}}}, "expected_revisions": map[string]any{"task#原+1": 7}}
	_, response := callTool(t, session, "work_prepare", args)
	if response.Status != "pending" || received.ExpectedRevisions["task#原+1"] != 7 {
		t.Fatalf("revision map lost opaque key: %+v", received)
	}
	args["request_id"] = "invalid"
	args["expected_revisions"] = map[string]any{"task#原+1": 0}
	_, response = callTool(t, session, "work_prepare", args)
	if response.Status != "refused" || calls.Load() != 1 {
		t.Fatal("invalid revision reached core")
	}
	tooMany := map[string]any{}
	for i := range 18 {
		tooMany[strings.Repeat("x", i+1)] = 1
	}
	args["expected_revisions"] = tooMany
	_, response = callTool(t, session, "work_prepare", args)
	if response.Status != "refused" || calls.Load() != 1 {
		t.Fatal("unbounded revision map reached core")
	}
}

func TestReturnedByteBudgetAndOversizedUnknownPreserveRecovery(t *testing.T) {
	t.Parallel()
	budget := &invocationBudget{}
	data, err := json.Marshal(strings.Repeat("x", 120<<10))
	if err != nil {
		t.Fatal(err)
	}
	for budget.Begin() {
		budget.Finish(responseResult(ports.WorkParticipantResponse{RequestID: "same-id", ReceiptID: "r", Status: "applied", Effect: "none", Data: data}))
	}
	if budget.calls >= workskillv1.MaxCallsPerAttempt || budget.returned > maxReturnedToolBytes || budget.reserved != 0 {
		t.Fatalf("byte lifetime not bounded: %+v", budget)
	}
	oversized, err := json.Marshal(strings.Repeat("x", maxToolResponseBytes))
	if err != nil {
		t.Fatal(err)
	}
	budget = &invocationBudget{}
	if !budget.Begin() {
		t.Fatal("fresh budget refused")
	}
	result := budget.Finish(responseResult(ports.WorkParticipantResponse{RequestID: "original#原+1", ReceiptID: "r", Status: "applied", Effect: "committed", Data: oversized}))
	var response ports.WorkParticipantResponse
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &response); err != nil {
		t.Fatal(err)
	}
	if response.Status != "unknown" || response.Effect != "unknown" || response.RequestID != "original#原+1" || len(response.Recovery) == 0 {
		t.Fatalf("oversized committed reply became false refusal: %+v", response)
	}
}
