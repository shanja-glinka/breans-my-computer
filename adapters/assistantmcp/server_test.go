package assistantmcp

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// bearerTransport presents the token of the server on every request.
type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	request := r.Clone(r.Context())
	request.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(request)
}

// recorder keeps the calls the host callback received, in order.
type recorder struct {
	mu    sync.Mutex
	calls []ports.AssistantToolCall
}

func (r *recorder) add(c ports.AssistantToolCall) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, c)
}

func (r *recorder) snapshot() []ports.AssistantToolCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

// applied answers every call as an applied one.
func applied(context.Context, ports.AssistantToolCall) (ports.AssistantToolResult, error) {
	return ports.AssistantToolResult{Outcome: "applied"}, nil
}

// start opens the server of tools, with an answer function, and returns it with the recorder of its calls.
func start(t *testing.T, tools []string, answer func(context.Context, ports.AssistantToolCall) (ports.AssistantToolResult, error)) (ports.ToolSession, *recorder) {
	t.Helper()
	rec := &recorder{}
	server, err := Factory{}.StartAssistant(t.Context(), tools, func(ctx context.Context, c ports.AssistantToolCall) (ports.AssistantToolResult, error) {
		rec.add(c)
		return answer(ctx, c)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	return server, rec
}

// connect opens an MCP client session on the server with its token.
func connect(t *testing.T, server ports.ToolSession) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: server.Address(), HTTPClient: &http.Client{Transport: bearerTransport{server.Token()}}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// textOf returns the text of the first content block of a tool result.
func textOf(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) != 1 {
		t.Fatalf("content blocks %d", len(res.Content))
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content %T", res.Content[0])
	}
	return text.Text
}

func TestStartRefusesAnyListOutsideTheRepresentativeActions(t *testing.T) {
	noop := func(context.Context, ports.AssistantToolCall) (ports.AssistantToolResult, error) {
		return ports.AssistantToolResult{}, nil
	}
	for _, tools := range [][]string{nil, {}, {"say", "work_read"}, {"say", "say"}} {
		if _, err := (Factory{}).StartAssistant(t.Context(), tools, noop); err == nil {
			t.Fatalf("tools %v started", tools)
		}
	}
}

func TestOffersExactlyTheNamedTools(t *testing.T) {
	server, _ := start(t, []string{"silent", "say"}, applied)
	listed, err := connect(t, server).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"say", "silent"}) {
		t.Fatalf("offered tools %v", names)
	}
}

func TestRefusesRequestsWithoutTheToken(t *testing.T) {
	server, _ := start(t, []string{"say"}, applied)
	for _, auth := range []string{"", "Bearer wrong"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.Address(), strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("authorization %q answered %d", auth, resp.StatusCode)
		}
	}
}

func TestForwardsEachCallWithItsArgumentsAndAFreshCallID(t *testing.T) {
	server, rec := start(t, []string{"say"}, applied)
	session := connect(t, server)
	for range 2 {
		res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "say", Arguments: map[string]any{"text": "hello"}})
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError || !strings.Contains(textOf(t, res), `"outcome":"applied"`) {
			t.Fatalf("applied call answered %+v", res)
		}
	}
	calls := rec.snapshot()
	if len(calls) != 2 || calls[0].Tool != "say" || !strings.Contains(string(calls[0].Arguments), `"text":"hello"`) {
		t.Fatalf("calls %+v", calls)
	}
	if calls[0].CallID == "" || calls[0].CallID == calls[1].CallID {
		t.Fatalf("call ids %q %q", calls[0].CallID, calls[1].CallID)
	}
}

func TestLocalWorkGitHubToolReturnsReadDataAndRejectsCredentialFields(t *testing.T) {
	const name = workbridgev1.GitHubToolName
	server, calls := start(t, []string{name}, func(context.Context, ports.AssistantToolCall) (ports.AssistantToolResult, error) {
		return ports.AssistantToolResult{Outcome: "applied", GitHub: &workbridgev1.GitHubToolOutput{Text: "selected file"}}, nil
	})
	session := connect(t, server)
	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{
		"op": "file", "owner": "example", "repo": "work", "path": "README.md",
	}})
	if err != nil || res.IsError || !strings.Contains(textOf(t, res), "selected file") {
		t.Fatalf("read returned %+v %v", res, err)
	}
	res, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{
		"op": "repos", "token": "fake-secret",
	}})
	if err == nil && !res.IsError || len(calls.snapshot()) != 1 {
		t.Fatalf("credential reached the host: %+v %v", res, err)
	}
}

func TestRefusesArgumentsOutsideTheSchemaBeforeTheHost(t *testing.T) {
	server, rec := start(t, []string{"say", "silent"}, applied)
	session := connect(t, server)
	cases := []struct {
		tool string
		args map[string]any
	}{
		{"say", map[string]any{"text": "hi", "messageId": "m1"}},
		{"say", map[string]any{}},
		{"say", map[string]any{"text": ""}},
		{"silent", map[string]any{"text": "hi"}},
	}
	for _, c := range cases {
		res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: c.tool, Arguments: c.args})
		if err == nil && !res.IsError {
			t.Fatalf("%s %v was accepted", c.tool, c.args)
		}
	}
	if calls := rec.snapshot(); len(calls) != 0 {
		t.Fatalf("refused arguments reached the host: %+v", calls)
	}
}

func TestHostFailureIsAnUnknownOutcomeAndADenialIsAnError(t *testing.T) {
	failing := func(context.Context, ports.AssistantToolCall) (ports.AssistantToolResult, error) {
		return ports.AssistantToolResult{}, errors.New("core down")
	}
	server, _ := start(t, []string{"say"}, failing)
	res, err := connect(t, server).CallTool(t.Context(), &mcp.CallToolParams{Name: "say", Arguments: map[string]any{"text": "hi"}})
	if err != nil || !res.IsError || !strings.Contains(textOf(t, res), "unknown") {
		t.Fatalf("host failure answered %+v err %v", res, err)
	}
	denied := func(context.Context, ports.AssistantToolCall) (ports.AssistantToolResult, error) {
		return ports.AssistantToolResult{Outcome: "denied", Reason: "preview_required"}, nil
	}
	server2, _ := start(t, []string{"say"}, denied)
	res, err = connect(t, server2).CallTool(t.Context(), &mcp.CallToolParams{Name: "say", Arguments: map[string]any{"text": "hi"}})
	if err != nil || !res.IsError || !strings.Contains(textOf(t, res), "preview_required") {
		t.Fatalf("denial answered %+v err %v", res, err)
	}
}
