package productmcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contextstate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestListResourcesPaginationContract(t *testing.T) {
	for _, scenario := range []struct {
		name string
		work bool
	}{
		{name: "work session", work: true},
		{name: "ordinary conversation", work: false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			exerciseListResourcesPaginationContract(t, scenario.work, false)
			exerciseListResourcesPaginationContract(t, scenario.work, true)
		})
	}
}

func exerciseListResourcesPaginationContract(t *testing.T, work, voice bool) {
	factory := Factory{ServesVoice: func() bool { return voice }}
	t.Helper()
	var calls []producttools.Call
	ctx, cancel := context.WithCancel(context.Background())
	read := func(_ context.Context, call producttools.Call) (producttools.Result, error) {
		result := producttools.Result{}
		if call.Cursor == 0 && call.Limit == producttools.MaxPage {
			next := 2
			result.NextCursor = &next
		}
		calls = append(calls, call)
		return result, nil
	}
	var session ports.ToolSession
	var err error
	if work {
		session, err = factory.StartWork(ctx, "", "", read)
	} else {
		session, err = factory.Start(ctx, read)
	}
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
	client := mcp.NewClient(&mcp.Implementation{Name: "pagination-fixture", Version: "1"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint:             session.Address(),
		HTTPClient:           &http.Client{Transport: bearerTransport{token: session.Token()}},
		DisableStandaloneSSE: true,
	}
	clientSession, err := client.Connect(requestCtx, transport, nil)
	if err != nil {
		t.Fatalf("connect loopback work MCP: %v", err)
	}
	t.Cleanup(func() {
		if err := clientSession.Close(); err != nil {
			t.Errorf("close pagination MCP client: %v", err)
		}
	})

	listed, err := clientSession.ListTools(requestCtx, nil)
	if err != nil {
		t.Fatalf("actual tools/list: %v", err)
	}
	tools := make(map[string]*mcp.Tool, len(listed.Tools))
	for _, tool := range listed.Tools {
		tools[tool.Name] = tool
	}
	// The main session's work server adds the one writing tool, record_memory (D-163 item 1); a chat turn's server stays read-only.
	// Every server also offers rich_check, the check of the look of a message (D-183 item 5).
	if tools[producttools.OpRichCheck] == nil {
		t.Fatal("the server omitted rich_check")
	}
	want := 4
	if work {
		want = 6
		if tools[producttools.OpRecordMemory] == nil || tools[producttools.OpWorkPortfolio] == nil {
			t.Fatal("the work server omitted record_memory or work_portfolio")
		}
	} else if tools[producttools.OpRecordMemory] != nil || tools[producttools.OpWorkPortfolio] != nil {
		t.Fatal("an ordinary chat server offers a native session tool")
	}
	if voice {
		want++
	}
	if (tools[producttools.OpTranscribeAudio] != nil) != voice {
		t.Fatalf("transcribe_audio availability differs from Core (voice %v)", voice)
	}
	if len(tools) != want {
		t.Fatalf("actual tools/list returned %d tools, want %d", len(tools), want)
	}
	listTool := tools["list_resources"]
	if listTool == nil {
		t.Fatal("actual tools/list omitted list_resources")
	}
	encodedSchema, err := json.Marshal(listTool.InputSchema)
	if err != nil {
		t.Fatalf("marshal listed input schema: %v", err)
	}
	var schema struct {
		Type                 string                    `json:"type"`
		Required             []string                  `json:"required"`
		AdditionalProperties *bool                     `json:"additionalProperties"`
		Properties           map[string]map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(encodedSchema, &schema); err != nil {
		t.Fatalf("decode listed input schema: %v", err)
	}
	if schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties {
		t.Fatalf("listed schema type/additionalProperties = %q/%v, want object/false", schema.Type, schema.AdditionalProperties)
	}
	if work {
		if !slices.Contains(schema.Required, "taskId") || !slices.Contains(schema.Required, "scopeDigest") {
			t.Fatalf("listed work schema required fields = %v, want taskId and scopeDigest", schema.Required)
		}
		if _, ok := schema.Properties["taskId"]; !ok {
			t.Fatal("listed work schema omitted taskId property")
		}
		if _, ok := schema.Properties["scopeDigest"]; !ok {
			t.Fatal("listed work schema omitted scopeDigest property")
		}
	} else {
		if slices.Contains(schema.Required, "taskId") || slices.Contains(schema.Required, "scopeDigest") {
			t.Fatalf("ordinary schema unexpectedly requires work scope fields: %v", schema.Required)
		}
		if _, ok := schema.Properties["taskId"]; ok {
			t.Fatal("ordinary schema exposed taskId")
		}
		if _, ok := schema.Properties["scopeDigest"]; ok {
			t.Fatal("ordinary schema exposed scopeDigest")
		}
	}
	if !schemaPropertyBound(schema.Properties["cursor"], "minimum", 0) || !schemaPropertyBound(schema.Properties["cursor"], "maximum", contextstate.ToolScopeLimit) {
		t.Fatalf("listed cursor bounds = %v, want 0..%d", schema.Properties["cursor"], contextstate.ToolScopeLimit)
	}
	if !schemaPropertyBound(schema.Properties["limit"], "minimum", 0) || !schemaPropertyBound(schema.Properties["limit"], "maximum", producttools.MaxPage) || !schemaPropertyBound(schema.Properties["limit"], "default", 20) {
		t.Fatalf("listed limit bounds/default = %v, want 0..%d, default 20", schema.Properties["limit"], producttools.MaxPage)
	}
	for _, phrase := range []string{"Cursor must be 0..2000", "Limit must be 0..40", "omitted or 0 uses 20", "1..40", "nextCursor", "truncated"} {
		if !strings.Contains(listTool.Description, phrase) {
			t.Errorf("listed description missing %q", phrase)
		}
	}
	if work {
		for _, phrase := range []string{"taskId", "scopeDigest"} {
			if !strings.Contains(listTool.Description, phrase) {
				t.Errorf("listed work description missing %q", phrase)
			}
		}
	}

	const taskID, scopeDigest = "task-123", "scope-digest-456"
	makeArgs := func(cursor, limit *int) map[string]any {
		args := make(map[string]any)
		if work {
			args["taskId"] = taskID
			args["scopeDigest"] = scopeDigest
		}
		if cursor != nil {
			args["cursor"] = *cursor
		}
		if limit != nil {
			args["limit"] = *limit
		}
		return args
	}
	callList := func(args map[string]any) (*mcp.CallToolResult, error) {
		t.Helper()
		return clientSession.CallTool(requestCtx, &mcp.CallToolParams{Name: "list_resources", Arguments: args})
	}
	assertAccepted := func(label string, args map[string]any, wantCursor, wantLimit int) *mcp.CallToolResult {
		t.Helper()
		before := len(calls)
		result, callErr := callList(args)
		if callErr != nil {
			t.Fatalf("%s call: %v", label, callErr)
		}
		if result.IsError {
			t.Fatalf("%s returned tool error: %v", label, result.Content)
		}
		if len(calls) != before+1 {
			t.Fatalf("%s reached product callback %d times, want exactly once", label, len(calls)-before)
		}
		got := calls[len(calls)-1]
		wantTaskID, wantScopeDigest := "", ""
		if work {
			wantTaskID, wantScopeDigest = taskID, scopeDigest
		}
		if got.Operation != "list_resources" || got.Cursor != wantCursor || got.Limit != wantLimit || got.WorkTaskID != wantTaskID || got.WorkScopeDigest != wantScopeDigest {
			t.Fatalf("%s callback call = %+v, want cursor=%d limit=%d task=%q scope=%q", label, got, wantCursor, wantLimit, wantTaskID, wantScopeDigest)
		}
		return result
	}
	assertPageCursor := func(label string, result *mcp.CallToolResult, want *int) *int {
		t.Helper()
		if len(result.Content) != 1 {
			t.Fatalf("%s returned %d content parts, want one metadata JSON part", label, len(result.Content))
		}
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok {
			t.Fatalf("%s returned %T, want JSON text content", label, result.Content[0])
		}
		var body producttools.Result
		if err := json.Unmarshal([]byte(text.Text), &body); err != nil {
			t.Fatalf("%s result JSON: %v", label, err)
		}
		if want == nil && body.NextCursor != nil || want != nil && (body.NextCursor == nil || *body.NextCursor != *want) {
			t.Fatalf("%s nextCursor = %v, want %v", label, body.NextCursor, want)
		}
		return body.NextCursor
	}

	assertPageCursor("omitted limit", assertAccepted("omitted limit", makeArgs(nil, nil), 0, 20), nil)
	zero := 0
	assertPageCursor("zero limit", assertAccepted("zero limit", makeArgs(nil, &zero), 0, 20), nil)
	forty := producttools.MaxPage
	fortyPage := assertAccepted("maximum page", makeArgs(nil, &forty), 0, producttools.MaxPage)
	nextCursor := assertPageCursor("maximum page", fortyPage, new(2))
	if nextCursor == nil {
		t.Fatal("maximum page omitted nextCursor required for the next page")
	}
	assertPageCursor("returned nextCursor page", assertAccepted("returned nextCursor page", makeArgs(nextCursor, &forty), *nextCursor, producttools.MaxPage), nil)

	assertRejectedBeforeRead := func(label string, args map[string]any, actionable string) {
		t.Helper()
		before := len(calls)
		result, callErr := callList(args)
		if callErr == nil && (result == nil || !result.IsError) {
			t.Fatalf("%s was not rejected", label)
		}
		if len(calls) != before {
			t.Fatalf("%s reached product callback before rejection", label)
		}
		if actionable != "" {
			message := ""
			if result != nil {
				for _, part := range result.Content {
					if text, ok := part.(*mcp.TextContent); ok {
						message += text.Text
					}
				}
			}
			if callErr != nil {
				message += callErr.Error()
			}
			if !strings.Contains(message, actionable) {
				t.Fatalf("%s error does not explain bound %q: %s", label, actionable, message)
			}
		}
	}
	if work {
		assertRejectedBeforeRead("missing taskId", map[string]any{"scopeDigest": scopeDigest}, "taskId")
		assertRejectedBeforeRead("missing scopeDigest", map[string]any{"taskId": taskID}, "scopeDigest")
	}
	additionalProperty := makeArgs(nil, nil)
	additionalProperty["unexpected"] = true
	assertRejectedBeforeRead("additional property", additionalProperty, "")
	tooMany := producttools.MaxPage + 60
	assertRejectedBeforeRead("limit exceeds maximum", makeArgs(nil, &tooMany), "40")
	negativeCursor := -1
	assertRejectedBeforeRead("negative cursor", makeArgs(&negativeCursor, &zero), "")
	outOfRangeCursor := contextstate.ToolScopeLimit + 1
	assertRejectedBeforeRead("cursor exceeds maximum", makeArgs(&outOfRangeCursor, &zero), "")
}

func schemaPropertyBound(property map[string]any, key string, want int) bool {
	got, ok := property[key].(float64)
	return ok && int(got) == want && got == float64(want)
}

func TestWorkSessionInitializationTracksAcceptedHandshakeOnly(t *testing.T) {
	var reads atomic.Int32
	start := func(t *testing.T) (context.CancelFunc, ports.WorkToolSession) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		session, err := (Factory{}).StartWork(ctx, "", "", func(context.Context, producttools.Call) (producttools.Result, error) {
			reads.Add(1)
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
		return cancel, session
	}

	t.Run("wrong token", func(t *testing.T) {
		_, session := start(t)
		status := postWorkMCP(t, session, "wrong-token", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","clientInfo":{"name":"fixture","version":"1"}}}`)
		if status != http.StatusUnauthorized || session.Initialized() {
			t.Fatalf("wrong-token response status=%d initialized=%v", status, session.Initialized())
		}
	})

	t.Run("malformed body", func(t *testing.T) {
		_, session := start(t)
		status := postWorkMCP(t, session, session.Token(), `{malformed`)
		if status != http.StatusBadRequest || session.Initialized() {
			t.Fatalf("malformed response status=%d initialized=%v", status, session.Initialized())
		}
	})

	t.Run("oversized body", func(t *testing.T) {
		_, session := start(t)
		status := postWorkMCP(t, session, session.Token(), strings.Repeat("x", maxRequestBytes+1))
		if status != http.StatusBadRequest || session.Initialized() {
			t.Fatalf("oversized response status=%d initialized=%v", status, session.Initialized())
		}
	})

	t.Run("catalog request is not a handshake", func(t *testing.T) {
		_, session := start(t)
		status := postWorkMCP(t, session, session.Token(), `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
		if status != http.StatusOK || session.Initialized() {
			t.Fatalf("catalog response status=%d initialized=%v", status, session.Initialized())
		}
	})

	t.Run("failed legacy handshake", func(t *testing.T) {
		_, session := start(t)
		status := postWorkMCP(t, session, session.Token(), `{"jsonrpc":"2.0","id":1,"method":"initialize","params":null}`)
		if status != http.StatusOK || session.Initialized() {
			t.Fatalf("failed-handshake response status=%d initialized=%v", status, session.Initialized())
		}
	})

	t.Run("legacy handshake without client identity is not trusted", func(t *testing.T) {
		_, session := start(t)
		status := postWorkMCP(t, session, session.Token(), `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{}}}`)
		if status != http.StatusOK || session.Initialized() {
			t.Fatalf("identity-less handshake response status=%d initialized=%v", status, session.Initialized())
		}
	})

	t.Run("accepted legacy handshake", func(t *testing.T) {
		_, session := start(t)
		status := postWorkMCP(t, session, session.Token(), `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"fixture","version":"1"}}}`)
		if status != http.StatusOK || !session.Initialized() {
			t.Fatalf("accepted legacy handshake response status=%d initialized=%v", status, session.Initialized())
		}
	})

	t.Run("pinned SDK modern discovery handshake", func(t *testing.T) {
		_, session := start(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		client := mcp.NewClient(&mcp.Implementation{Name: "fixture-client", Version: "1"}, nil)
		transport := &mcp.StreamableClientTransport{
			Endpoint:             session.Address(),
			HTTPClient:           &http.Client{Transport: bearerTransport{token: session.Token()}},
			DisableStandaloneSSE: true,
		}
		clientSession, err := client.Connect(ctx, transport, nil)
		if err != nil {
			t.Fatalf("pinned SDK connect: %v", err)
		}
		t.Cleanup(func() {
			if err := clientSession.Close(); err != nil {
				t.Errorf("close initialized MCP client: %v", err)
			}
		})
		if !session.Initialized() {
			t.Fatal("successful server/discover did not mark the work session initialized")
		}
	})

	if got := reads.Load(); got != 0 {
		t.Fatalf("handshake/catalog requests reached product read callback %d times", got)
	}
}

func postWorkMCP(t *testing.T, session ports.WorkToolSession, token, body string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, session.Address(), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-11-25")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Errorf("drain MCP response body: %v", err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Errorf("close MCP response body: %v", err)
	}
	return resp.StatusCode
}

type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header = req.Header.Clone()
	clone.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(clone)
}
