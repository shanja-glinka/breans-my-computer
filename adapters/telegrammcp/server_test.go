package telegrammcp

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// bearerTransport presents the token of the server on every request.
type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	request := r.Clone(r.Context())
	request.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(request)
}

// recordedCall is one call the service received.
type recordedCall struct {
	tool, actionKey, args string
}

// fakeService records the calls it receives and answers with text, or with err when it is set.
type fakeService struct {
	mu    sync.Mutex
	calls []recordedCall
	text  string
	err   error
}

func (f *fakeService) Call(_ context.Context, tool, actionKey string, args json.RawMessage) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, recordedCall{tool: tool, actionKey: actionKey, args: string(args)})
	return f.text, f.err
}

func (f *fakeService) snapshot() []recordedCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// start opens the server of tools over svc.
func start(t *testing.T, tools []string, scope string, svc ports.TelegramToolService) ports.ToolSession {
	t.Helper()
	server, err := Factory{}.Start(t.Context(), tools, scope, svc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	return server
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

// textOf returns the text of the one content block of a tool result.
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

func TestStartRefusesAnyUnusableList(t *testing.T) {
	svc := &fakeService{}
	cases := []struct {
		name  string
		tools []string
		scope string
		svc   ports.TelegramToolService
	}{
		{"no tools", nil, "thread:turn", svc},
		{"unknown tool", []string{"telegram_status", "work_read"}, "thread:turn", svc},
		{"repeated tool", []string{"telegram_send", "telegram_send"}, "thread:turn", svc},
		{"no scope", []string{"telegram_status"}, "", svc},
		{"no service", []string{"telegram_status"}, "thread:turn", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := (Factory{}).Start(t.Context(), c.tools, c.scope, c.svc); err == nil {
				t.Fatalf("tools %v started", c.tools)
			}
		})
	}
}

func TestOffersExactlyTheNamedToolsWithTheirSchemas(t *testing.T) {
	server := start(t, []string{"telegram_send", "telegram_status"}, "thread:turn", &fakeService{})
	listed, err := connect(t, server).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if strings.Join(names, ",") != "telegram_send,telegram_status" {
		t.Fatalf("offered tools %v", names)
	}
}

func TestCallReachesTheServiceWithTheScopeOfTheAttempt(t *testing.T) {
	svc := &fakeService{text: `{"status":"sent"}`}
	server := start(t, []string{"telegram_send"}, "thread:turn", svc)
	session := connect(t, server)
	for range 2 {
		res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "telegram_send", Arguments: map[string]any{"peer": "me", "text": "hi"}})
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError || textOf(t, res) != `{"status":"sent"}` {
			t.Fatalf("answer: error %t, text %s", res.IsError, textOf(t, res))
		}
	}
	calls := svc.snapshot()
	if len(calls) != 2 || calls[0].tool != "telegram_send" || calls[0].actionKey != "thread:turn" {
		t.Fatalf("calls: %+v", calls)
	}
	if calls[1].actionKey != "thread:turn" {
		t.Fatal("the second call left the scope of the attempt")
	}
	var args map[string]string
	if err := json.Unmarshal([]byte(calls[0].args), &args); err != nil || args["peer"] != "me" || args["text"] != "hi" {
		t.Fatalf("arguments: %s (%v)", calls[0].args, err)
	}
}

func TestServiceFailureIsAnErrorResultTheModelReads(t *testing.T) {
	svc := &fakeService{err: ports.ErrTelegramNotLoggedIn}
	server := start(t, []string{"telegram_dialogs"}, "thread:turn", svc)
	res, err := connect(t, server).CallTool(t.Context(), &mcp.CallToolParams{Name: "telegram_dialogs", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || textOf(t, res) != ports.ErrTelegramNotLoggedIn.Error() {
		t.Fatalf("failure answer: error %t, text %q", res.IsError, textOf(t, res))
	}
}

func TestRequestWithoutTheTokenIsRefused(t *testing.T) {
	server := start(t, []string{"telegram_status"}, "thread:turn", &fakeService{})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.Address(), strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close() //nolint:errcheck // a test reads only the status
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d without the token", res.StatusCode)
	}
}
