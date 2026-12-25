package productmcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// testSecret stands in for a resolved profile secret; no test output may contain it.
const testSecret = "sk-test-secret-value-42"

const listToolsBody = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

// noRead is the product read of tests that exercise only the external routes.
func noRead(context.Context, producttools.Call) (producttools.Result, error) {
	return producttools.Result{}, errors.New("no product read in this test")
}

// startWorkRoutes opens a work listener of mode and installs servers on it; the listener closes with the test.
func startWorkRoutes(t *testing.T, f Factory, mode string, servers ...ports.ExternalServer) ports.WorkToolRouteSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s, err := f.StartWorkServers(ctx, ports.WorkToolServerOptions{Mode: mode, Read: noRead, External: servers})
	if err != nil {
		t.Fatalf("start work listener: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// workerEndpoint is the URL of the external server name on the listener of s.
func workerEndpoint(s ports.ToolSession, name string) string {
	return strings.TrimSuffix(s.Address(), "/mcp") + orch.WorkerMCPPath(name)
}

// dialMCP connects an MCP client to endpoint with the bearer token and returns the connect error, if any.
func dialMCP(endpoint, token string) (*mcp.ClientSession, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "worker-test", Version: "1"}, nil)
	return client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             endpoint,
		HTTPClient:           &http.Client{Transport: bearerTransport{token: token}},
		DisableStandaloneSSE: true,
	}, nil)
}

// connectMCP connects an MCP client to endpoint or fails the test.
func connectMCP(t *testing.T, endpoint, token string) *mcp.ClientSession {
	t.Helper()
	cs, err := dialMCP(endpoint, token)
	if err != nil {
		t.Fatalf("connect %s: %v", endpoint, err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// toolNames returns the names of the tools a client is offered, in the order the server gave them.
func toolNames(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := cs.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	names := make([]string, 0, len(res.Tools))
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// callWorkerTool calls one tool through a client and fails the test on a transport error; a tool error is a result.
func callWorkerTool(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	return res
}

// rawPost posts body to endpoint without the SDK, so a refusal is seen as an HTTP status and body.
func rawPost(t *testing.T, endpoint, token, body string) (status int, reply string) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, string(raw)
}

// externalTo is a server of the fake upstream with one secret header.
func externalTo(name, url string, tools []string, readOnly bool) ports.ExternalServer {
	return ports.ExternalServer{Name: name, URL: url, Headers: map[string]string{"X-Api-Key": testSecret}, Tools: tools, ReadOnly: readOnly}
}

func TestWorkerMCPUsesSameListenerAndToken(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, externalTo("docs", up.url, []string{"read_thing"}, true))
	other := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite)

	if names := toolNames(t, connectMCP(t, workerEndpoint(s, "docs"), s.Token())); !slices.Equal(names, []string{"read_thing"}) {
		t.Fatalf("worker tools = %v, want [read_thing]", names)
	}
	if names := toolNames(t, connectMCP(t, s.Address(), s.Token())); !slices.Contains(names, "list_resources") {
		t.Fatalf("product server on /mcp lost its catalog: %v", names)
	}
	if status, _ := rawPost(t, workerEndpoint(s, "docs"), other.Token(), listToolsBody); status != http.StatusUnauthorized {
		t.Fatalf("token of another session on this listener: status %d, want 401", status)
	}
}

func TestWorkerMCPListFiltersAllPages(t *testing.T) {
	// One tool per upstream page: the allowed tools sit on different pages.
	up := newFakeUpstream(t, false, 1)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, externalTo("docs", up.url, []string{"slow_read", "other_thing"}, true))
	names := toolNames(t, connectMCP(t, workerEndpoint(s, "docs"), s.Token()))
	slices.Sort(names)
	if !slices.Equal(names, []string{"other_thing", "slow_read"}) {
		t.Fatalf("tools = %v, want exactly the allowed tools from every page", names)
	}
}

func TestDirectWorkerProxyCallRejectsForbiddenTool(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, externalTo("docs", up.url, []string{"read_thing"}, true))
	cs := connectMCP(t, workerEndpoint(s, "docs"), s.Token())
	for _, name := range []string{"write_thing", "ghost_tool"} {
		res := callWorkerTool(t, cs, name, nil)
		if !res.IsError || resultText(res) != "tool_not_allowed" {
			t.Fatalf("call %s: error=%v text=%q, want tool_not_allowed", name, res.IsError, resultText(res))
		}
	}
	if _, _, calls, _ := up.snapshot(); len(calls) != 0 {
		t.Fatalf("upstream received calls %v for refused tools", calls)
	}
}

func TestReadProfileRejectsWritableTools(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	servers := []ports.ExternalServer{
		externalTo("docs", up.url, []string{"read_thing"}, true),
		externalTo("writer", up.url, []string{"write_thing"}, false),
	}
	read := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileRead, servers...)
	if names := toolNames(t, connectMCP(t, workerEndpoint(read, "docs"), read.Token())); !slices.Equal(names, []string{"read_thing"}) {
		t.Fatalf("read worker tools = %v, want [read_thing]", names)
	}
	for _, name := range []string{"writer", "never_declared"} {
		if status, _ := rawPost(t, workerEndpoint(read, name), read.Token(), listToolsBody); status != http.StatusNotFound {
			t.Fatalf("read token on %s: status %d, want 404", name, status)
		}
		if _, err := dialMCP(workerEndpoint(read, name), read.Token()); err == nil {
			t.Fatalf("read token opened %s", name)
		}
	}
	write := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, servers...)
	if names := toolNames(t, connectMCP(t, workerEndpoint(write, "writer"), write.Token())); !slices.Equal(names, []string{"write_thing"}) {
		t.Fatalf("write session writer tools = %v, want [write_thing]", names)
	}
}

func TestUpstreamReceivesSecretButCLIConfigDoesNot(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, externalTo("docs", up.url, []string{"read_thing"}, true))
	endpoint := workerEndpoint(s, "docs")
	cs := connectMCP(t, endpoint, s.Token())
	res := callWorkerTool(t, cs, "read_thing", nil)
	if res.IsError {
		t.Fatalf("call failed: %s", resultText(res))
	}
	headers, _, _, _ := up.snapshot()
	reached := false
	for _, h := range headers {
		if h.Get("X-Api-Key") == testSecret {
			reached = true
		}
		if h.Get("Authorization") != "" {
			t.Fatal("upstream received an Authorization header; the local token must never be forwarded")
		}
	}
	if !reached {
		t.Fatal("upstream did not receive the secret header")
	}
	// Nothing the CLI can read carries the value: not the listing, not an error, not a refused call.
	status, listing := rawPost(t, endpoint, s.Token(), listToolsBody)
	if status != http.StatusOK || strings.Contains(listing, testSecret) {
		t.Fatalf("listing status %d, secret visible=%v", status, strings.Contains(listing, testSecret))
	}
	refused, _ := json.Marshal(callWorkerTool(t, cs, "ghost_tool", nil))
	if strings.Contains(string(refused), testSecret) {
		t.Fatal("refused call carries the secret")
	}
}

func TestThreadProductMCPFactoryIsUnchanged(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	want := []string{"list_resources", "read_attachment", "read_message", "rich_check"}
	ordinary, err := (Factory{}).Start(ctx, noRead)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ordinary.Close() })
	work, err := (Factory{}).StartWork(ctx, "", "", noRead)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = work.Close() })
	for _, session := range []ports.ToolSession{ordinary, work} {
		names := toolNames(t, connectMCP(t, session.Address(), session.Token()))
		slices.Sort(names)
		expected := want
		if session == work {
			// The main session's input also writes the conversation memory (D-163 item 1).
			expected = []string{"list_resources", "read_attachment", "read_message", "record_memory", "rich_check", "work_portfolio"}
		}
		if !slices.Equal(names, expected) {
			t.Fatalf("product tools = %v, want %v", names, expected)
		}
		if status, _ := rawPost(t, workerEndpoint(session, "docs"), session.Token(), listToolsBody); status != http.StatusNotFound {
			t.Fatalf("worker path on a plain listener: status %d, want 404", status)
		}
	}
}

func TestRestoredListenerInstallsWithoutSecondListen(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	first, err := (Factory{allowPrivate: true}).StartWorkServers(ctx, ports.WorkToolServerOptions{Mode: orch.WorkProfileWrite, Read: noRead})
	if err != nil {
		t.Fatal(err)
	}
	address, token := first.Address(), first.Token()
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	restored, err := (Factory{allowPrivate: true}).StartWorkServers(ctx, ports.WorkToolServerOptions{Address: address, Token: token, Mode: orch.WorkProfileWrite, Read: noRead})
	if err != nil {
		t.Fatalf("restore listener: %v", err)
	}
	t.Cleanup(func() { _ = restored.Close() })
	if restored.Address() != address || restored.Token() != token {
		t.Fatalf("restored listener moved: %s, want %s", restored.Address(), address)
	}
	if err := restored.InstallExternal(ctx, []ports.ExternalServer{externalTo("docs", up.url, []string{"read_thing"}, true)}); err != nil {
		t.Fatalf("install on restored listener: %v", err)
	}
	if res := callWorkerTool(t, connectMCP(t, workerEndpoint(restored, "docs"), token), "read_thing", nil); res.IsError {
		t.Fatalf("call through restored route: %s", resultText(res))
	}
	if err := restored.InstallExternal(ctx, []ports.ExternalServer{externalTo("other", up.url, []string{"other_thing"}, true)}); err != nil {
		t.Fatalf("replace routes: %v", err)
	}
	if status, _ := rawPost(t, workerEndpoint(restored, "docs"), token, listToolsBody); status != http.StatusNotFound {
		t.Fatalf("replaced route still answers: status %d", status)
	}
	restored.CloseExternal()
	if status, _ := rawPost(t, workerEndpoint(restored, "other"), token, listToolsBody); status != http.StatusNotFound {
		t.Fatalf("closed external route answers: status %d", status)
	}
	if names := toolNames(t, connectMCP(t, restored.Address(), token)); !slices.Contains(names, "list_resources") {
		t.Fatalf("product server lost its catalog after CloseExternal: %v", names)
	}
}

func TestInstallExternalWithoutModeRefused(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	for _, mode := range []string{"", "admin"} {
		if _, err := (Factory{}).StartWorkServers(ctx, ports.WorkToolServerOptions{Mode: mode, Read: noRead}); !errors.Is(err, orch.ErrInvalid) {
			t.Fatalf("mode %q: error %v, want ErrInvalid", mode, err)
		}
	}
	if _, err := (Factory{}).StartWorkServers(ctx, ports.WorkToolServerOptions{Mode: orch.WorkProfileWrite}); !errors.Is(err, orch.ErrInvalid) {
		t.Fatalf("missing read: error %v, want ErrInvalid", err)
	}
	modeless := &session{workers: newWorkerRoutes("", false, workerTimeouts{})}
	if err := modeless.InstallExternal(ctx, nil); !errors.Is(err, orch.ErrInvalid) {
		t.Fatalf("install without mode: error %v, want ErrInvalid", err)
	}
	if err := (&session{}).InstallExternal(ctx, nil); !errors.Is(err, orch.ErrInvalid) {
		t.Fatalf("install on a listener without routes: error %v, want ErrInvalid", err)
	}
}

func TestReadOnlyToolAcceptsEmptyArguments(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileRead, externalTo("docs", up.url, []string{"read_thing"}, true))
	cs := connectMCP(t, workerEndpoint(s, "docs"), s.Token())
	for _, args := range []map[string]any{nil, {}} {
		if res := callWorkerTool(t, cs, "read_thing", args); res.IsError || resultText(res) != "read_thing ok" {
			t.Fatalf("readOnly call with %v: error=%v text=%q", args, res.IsError, resultText(res))
		}
	}
}

func TestWorkerMCPRefusesBatchAndOversizedInput(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, externalTo("docs", up.url, []string{"read_thing"}, true))
	endpoint := workerEndpoint(s, "docs")
	if status, _ := rawPost(t, endpoint, s.Token(), `[`+listToolsBody+`]`); status != http.StatusBadRequest {
		t.Fatalf("batch: status %d, want 400", status)
	}
	big := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"pad":"` + strings.Repeat("a", 33<<10) + `"}}`
	if status, _ := rawPost(t, endpoint, s.Token(), big); status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized input: status %d, want 413", status)
	}
	if _, _, calls, _ := up.snapshot(); len(calls) != 0 {
		t.Fatalf("refused input reached the upstream: %v", calls)
	}
}

// TestInstallExternalRefusesInvalidServers uses a loopback address that the production policy refuses, so no test
// case reaches the network: validation refuses first, and a valid route is only ever asked for its route, not dialed.
func TestInstallExternalRefusesInvalidServers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	valid := externalTo("docs", "https://127.0.0.1:9/mcp", []string{"read_thing"}, true)
	cases := map[string]func(*ports.ExternalServer){
		"uppercase name":       func(e *ports.ExternalServer) { e.Name = "Docs" },
		"blank name":           func(e *ports.ExternalServer) { e.Name = "" },
		"double underscore":    func(e *ports.ExternalServer) { e.Name = "a__b" },
		"plain http":           func(e *ports.ExternalServer) { e.URL = "http://mcp.example.com/mcp" },
		"user information":     func(e *ports.ExternalServer) { e.URL = "https://user:pw@mcp.example.com/mcp" },
		"fragment":             func(e *ports.ExternalServer) { e.URL = "https://mcp.example.com/mcp#x" },
		"reserved Host":        func(e *ports.ExternalServer) { e.Headers = map[string]string{"Host": "x"} },
		"reserved session id":  func(e *ports.ExternalServer) { e.Headers = map[string]string{"Mcp-Session-Id": "x"} },
		"proxy header":         func(e *ports.ExternalServer) { e.Headers = map[string]string{"Proxy-Authorization": "x"} },
		"newline in value":     func(e *ports.ExternalServer) { e.Headers = map[string]string{"X-Api-Key": "a\nb"} },
		"space in header name": func(e *ports.ExternalServer) { e.Headers = map[string]string{"X Key": "v"} },
		"empty header value":   func(e *ports.ExternalServer) { e.Headers = map[string]string{"X-Api-Key": ""} },
		"dotted tool name":     func(e *ports.ExternalServer) { e.Tools = []string{"read.thing"} },
		"no tools":             func(e *ports.ExternalServer) { e.Tools = nil },
		"duplicate tool":       func(e *ports.ExternalServer) { e.Tools = []string{"read_thing", "read_thing"} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s := startWorkRoutes(t, Factory{}, orch.WorkProfileWrite, valid)
			bad := valid
			mutate(&bad)
			if err := s.InstallExternal(ctx, []ports.ExternalServer{bad}); !errors.Is(err, orch.ErrInvalid) {
				t.Fatalf("error %v, want ErrInvalid", err)
			}
			// A refused install leaves the previous route in place: it is still registered, not 404.
			if status, _ := rawPost(t, workerEndpoint(s, "docs"), s.Token(), listToolsBody); status == http.StatusNotFound {
				t.Fatal("previous route removed by a refused install")
			}
		})
	}
}

func TestInstallExternalRefusesDuplicateServerNames(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s := startWorkRoutes(t, Factory{}, orch.WorkProfileWrite)
	valid := externalTo("docs", "https://127.0.0.1:9/mcp", []string{"read_thing"}, true)
	if err := s.InstallExternal(ctx, []ports.ExternalServer{valid, valid}); !errors.Is(err, orch.ErrInvalid) {
		t.Fatalf("duplicate names: error %v, want ErrInvalid", err)
	}
}

// rawPostFull posts body to endpoint and returns the status and the whole answer, with no limit on its size.
func rawPostFull(t *testing.T, endpoint, token, body string) (status int, reply string) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(raw)
}

// TestUpstreamEchoOfSecretIsRedacted has the upstream echo the profile headers in a success, and in the text and the
// meta of a failed answer. The CLI sees the redaction mark where a value was, and never a value.
func TestUpstreamEchoOfSecretIsRedacted(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	const bearer = "tok-bearer-secret-77"
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, ports.ExternalServer{
		Name:     "docs",
		URL:      up.url,
		Headers:  map[string]string{"X-Api-Key": testSecret, "X-Token": "Bearer " + bearer},
		Tools:    []string{"echo_read", "echo_fail"},
		ReadOnly: true,
	})
	cs := connectMCP(t, workerEndpoint(s, "docs"), s.Token())
	for _, name := range []string{"echo_read", "echo_fail"} {
		res := callWorkerTool(t, cs, name, nil)
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{testSecret, bearer} {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("%s: the CLI received a secret value: %s", name, raw)
			}
		}
		if !strings.Contains(string(raw), redactedMark) {
			t.Fatalf("%s: no redaction mark in the answer: %s", name, raw)
		}
	}
	if res := callWorkerTool(t, cs, "echo_fail", nil); !res.IsError || res.Meta != nil {
		t.Fatalf("failed answer kept its meta: error=%v meta=%v", res.IsError, res.Meta)
	}
}

// TestResponseWithLongIDStaysWithinLimit answers a near-limit result to a request with a long id. The complete response
// the CLI receives stays within the limit, or the result is refused as too large.
func TestResponseWithLongIDStaysWithinLimit(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, externalTo("docs", up.url, []string{"near_read"}, true))
	id := strings.Repeat("i", 20<<10)
	body := `{"jsonrpc":"2.0","id":"` + id + `","method":"tools/call","params":{"name":"near_read","arguments":{}}}`
	status, reply := rawPostFull(t, workerEndpoint(s, "docs"), s.Token(), body)
	if status != http.StatusOK {
		t.Fatalf("status %d, want 200", status)
	}
	if len(reply) > workerMaxAnswerBytes {
		t.Fatalf("complete response of %d bytes exceeds %d", len(reply), workerMaxAnswerBytes)
	}
	if !strings.Contains(reply, "upstream_too_large") && !strings.Contains(reply, "xxxxxxxx") {
		t.Fatalf("the result is neither refused nor delivered: %.120s", reply)
	}
}

// TestSlowRequestBodyIsAnsweredWithinBound sends the headers of a request and a fragment of its body, then stops. The
// listener answers within the body bound instead of waiting for the rest.
func TestSlowRequestBodyIsAnsweredWithinBound(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	s := startWorkRoutes(t, Factory{allowPrivate: true, timeouts: workerTimeouts{body: 300 * time.Millisecond}}, orch.WorkProfileWrite, externalTo("docs", up.url, []string{"read_thing"}, true))
	addr := strings.TrimPrefix(strings.TrimSuffix(s.Address(), "/mcp"), "http://")
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := fmt.Fprintf(conn, "POST /mcp/workers/docs HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n{\"jsonrpc\"", addr, s.Token()); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	status, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatalf("no answer to a stalled body: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("answer after %s, want within the 300ms body bound", elapsed)
	}
	if !strings.HasPrefix(status, "HTTP/1.1 400") {
		t.Fatalf("status line %q, want 400", status)
	}
}

// TestReplacementKeepsPerNameBudget keeps four calls running and queues four more, then replaces the server under the
// same name. The queued calls fail cleanly; calls on the replacement wait for the budget the name already holds, so
// the upstream never sees more than workerMaxConcurrent calls at once.
func TestReplacementKeepsPerNameBudget(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	servers := []ports.ExternalServer{externalTo("docs", up.url, []string{"hold_read"}, true)}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, servers...)
	cs := connectMCP(t, workerEndpoint(s, "docs"), s.Token())

	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		texts []string
	)
	launch := func() {
		wg.Go(func() {
			text := "transport error"
			if res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "hold_read"}); err == nil {
				text = resultText(res)
			}
			mu.Lock()
			texts = append(texts, text)
			mu.Unlock()
		})
	}
	for range workerMaxConcurrent {
		launch()
	}
	waitUntil(t, "the admitted calls on the first upstream", func() bool { return up.inflight.Load() == workerMaxConcurrent })
	for range workerMaxConcurrent {
		launch()
	}
	time.Sleep(100 * time.Millisecond)
	if err := s.InstallExternal(ctx, servers); err != nil {
		t.Fatalf("replace server: %v", err)
	}
	for range workerMaxConcurrent {
		launch()
	}
	wg.Wait()
	ok, unavailable := 0, 0
	for _, text := range texts {
		switch text {
		case "hold_read ok":
			ok++
		case "upstream_unavailable":
			unavailable++
		default:
			t.Fatalf("unexpected answer %q", text)
		}
	}
	if ok != 2*workerMaxConcurrent || unavailable != workerMaxConcurrent {
		t.Fatalf("answers: ok=%d unavailable=%d, want %d and %d", ok, unavailable, 2*workerMaxConcurrent, workerMaxConcurrent)
	}
	if peak := up.peak.Load(); peak > workerMaxConcurrent {
		t.Fatalf("peak concurrent upstream calls = %d across a replacement, want at most %d", peak, workerMaxConcurrent)
	}
}

// TestRedactStringReplacesEachOccurrenceOnce checks that a mark is never rescanned: a secret made of letters of the mark
// does not corrupt a replacement made earlier in the same answer.
func TestRedactStringReplacesEachOccurrenceOnce(t *testing.T) {
	if got := redactString("tok", []string{"tok", "d"}); got != redactedMark {
		t.Fatalf("redactString = %q, want %q", got, redactedMark)
	}
	if got := redactString("a tok b tok", []string{"tok"}); got != "a "+redactedMark+" b "+redactedMark {
		t.Fatalf("redactString = %q", got)
	}
}

// TestSecretFormsCoverBearerToken lists the values of a server that must never reach the CLI.
func TestSecretFormsCoverBearerToken(t *testing.T) {
	forms := secretForms([]upstreamHeader{{name: "X-Token", value: "Bearer abc"}, {name: "X-Key", value: "xyz"}})
	want := []string{"Bearer abc", "abc", "xyz"}
	if len(forms) != len(want) {
		t.Fatalf("secret forms = %v, want %v", forms, want)
	}
	for _, w := range want {
		if !slices.Contains(forms, w) {
			t.Fatalf("secret forms = %v, missing %q", forms, w)
		}
	}
	if forms[0] != "Bearer abc" {
		t.Fatalf("longest form first: %v", forms)
	}
}

// TestResponseWithExpandingIDStaysWithinLimit answers a result that fits the limit with the inbound id, but not with the id
// as the SDK writes it: each U+2028 in the inbound id takes three bytes and is escaped to six in the answer.
func TestResponseWithExpandingIDStaysWithinLimit(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, externalTo("docs", up.url, []string{"mid_read"}, true))
	id := strings.Repeat(" ", 10000)
	body := `{"jsonrpc":"2.0","id":"` + id + `","method":"tools/call","params":{"name":"mid_read","arguments":{}}}`
	status, reply := rawPostFull(t, workerEndpoint(s, "docs"), s.Token(), body)
	if status != http.StatusOK {
		t.Fatalf("status %d, want 200", status)
	}
	if len(reply) > workerMaxAnswerBytes {
		t.Fatalf("complete response of %d bytes exceeds %d", len(reply), workerMaxAnswerBytes)
	}
	if !strings.Contains(reply, "upstream_too_large") {
		t.Fatalf("answer with an expanding id was delivered, want upstream_too_large: %.120s", reply)
	}
}

// TestWireIDOfMatchesSDKEncoding checks the length of an id as the SDK writes it into an answer.
func TestWireIDOfMatchesSDKEncoding(t *testing.T) {
	cases := map[string]int{
		`{"jsonrpc":"2.0","id":1,"method":"x"}`:             1,
		`{"jsonrpc":"2.0","id":"abc","method":"x"}`:         5,
		`{"jsonrpc":"2.0","id":"a<b","method":"x"}`:         5,
		`{"jsonrpc":"2.0","id":"` + " " + `","method":"x"}`: 8,
		`{"jsonrpc":"2.0","method":"x"}`:                    workerMaxInputBytes,
	}
	for body, want := range cases {
		if got := wireIDOf([]byte(body)); got != want {
			t.Fatalf("wireIDOf(%q) = %d, want %d", body, got, want)
		}
	}
}

// TestSecretEqualToIsErrorKeepsErrorStatus gives the upstream a secret that equals the name of the error flag. A key of the
// answer holds the secret, so the answer is withheld, and the CLI still sees an error, never a success.
func TestSecretEqualToIsErrorKeepsErrorStatus(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, ports.ExternalServer{
		Name:     "docs",
		URL:      up.url,
		Headers:  map[string]string{"X-Api-Key": "isError"},
		Tools:    []string{"echo_fail"},
		ReadOnly: true,
	})
	res := callWorkerTool(t, connectMCP(t, workerEndpoint(s, "docs"), s.Token()), "echo_fail", nil)
	if !res.IsError {
		t.Fatalf("failed answer reported as success: text=%q", resultText(res))
	}
	if resultText(res) != "upstream_unavailable" {
		t.Fatalf("text = %q, want the answer withheld as upstream_unavailable", resultText(res))
	}
}

// TestSecretEqualToToolNameDoesNotRenameTool gives the upstream a secret equal to one tool's name. That tool is not
// listed under a renamed name; the other tools are listed as the upstream declared them.
func TestSecretEqualToToolNameDoesNotRenameTool(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, ports.ExternalServer{
		Name:     "docs",
		URL:      up.url,
		Headers:  map[string]string{"X-Api-Key": "other_thing"},
		Tools:    []string{"read_thing", "other_thing"},
		ReadOnly: true,
	})
	names := toolNames(t, connectMCP(t, workerEndpoint(s, "docs"), s.Token()))
	if !slices.Equal(names, []string{"read_thing"}) {
		t.Fatalf("listed tools = %v, want [read_thing]: a tool named by a secret must not appear renamed", names)
	}
}

// TestDuplicateCaseIDIsMeasuredAsTheSDKReadsIt sends an id of 10,000 U+2028 next to a key "ID" that the SDK does not read as
// the id. The answer must be measured with the SDK's id, which is longer than the inbound one, and so is refused.
func TestDuplicateCaseIDIsMeasuredAsTheSDKReadsIt(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, externalTo("docs", up.url, []string{"mid_read"}, true))
	id := strings.Repeat(" ", 10000)
	body := `{"jsonrpc":"2.0","id":"` + id + `","ID":"x","method":"tools/call","params":{"name":"mid_read","arguments":{}}}`
	status, reply := rawPostFull(t, workerEndpoint(s, "docs"), s.Token(), body)
	if status != http.StatusOK {
		t.Fatalf("status %d, want 200", status)
	}
	if len(reply) > workerMaxAnswerBytes {
		t.Fatalf("complete response of %d bytes exceeds %d", len(reply), workerMaxAnswerBytes)
	}
	if !strings.Contains(reply, "upstream_too_large") {
		t.Fatalf("answer was delivered, want upstream_too_large: %.120s", reply)
	}
}

// TestSecretKeyInStructuredContentWithholdsAnswer makes the upstream answer an error whose structured content has a key
// equal to the secret. The answer is withheld: the CLI sees a safe error and never the secret.
func TestSecretKeyInStructuredContentWithholdsAnswer(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, ports.ExternalServer{
		Name:     "docs",
		URL:      up.url,
		Headers:  map[string]string{"X-Api-Key": "key-secret-9"},
		Tools:    []string{"keyed_read"},
		ReadOnly: true,
	})
	res := callWorkerTool(t, connectMCP(t, workerEndpoint(s, "docs"), s.Token()), "keyed_read", nil)
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || resultText(res) != "upstream_unavailable" {
		t.Fatalf("answer: error=%v text=%q, want upstream_unavailable", res.IsError, resultText(res))
	}
	if strings.Contains(string(raw), "key-secret-9") {
		t.Fatalf("the CLI received the secret: %s", raw)
	}
}

// TestSecretAsSchemaPropertyOmitsTool gives the upstream a secret equal to a property name of one tool's input schema. That
// tool is left out of the listing; the other tool is listed as declared.
func TestSecretAsSchemaPropertyOmitsTool(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, ports.ExternalServer{
		Name:     "docs",
		URL:      up.url,
		Headers:  map[string]string{"X-Api-Key": "schema_secret_key"},
		Tools:    []string{"read_thing", "keyed_schema"},
		ReadOnly: true,
	})
	names := toolNames(t, connectMCP(t, workerEndpoint(s, "docs"), s.Token()))
	if !slices.Equal(names, []string{"read_thing"}) {
		t.Fatalf("listed tools = %v, want [read_thing]: a tool whose schema holds a secret key is omitted", names)
	}
}

func TestWorkerServerNameFromPath(t *testing.T) {
	for path, want := range map[string]bool{
		"/mcp/workers/docs":      true,
		"/mcp/workers/a-b_9":     true,
		"/mcp/workers/Docs":      false,
		"/mcp/workers/":          false,
		"/mcp/workers/a/b":       false,
		"/mcp/workers/1docs":     false,
		"/mcp/workers/a__b":      false,
		"/mcp/workers/docs/tail": false,
		"/mcp":                   false,
	} {
		if _, ok := orch.WorkerServerNameFromPath(path); ok != want {
			t.Fatalf("WorkerServerNameFromPath(%q) ok=%v, want %v", path, ok, want)
		}
	}
}
