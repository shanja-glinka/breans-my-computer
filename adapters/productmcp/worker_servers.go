package productmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/richcheckmcp"
)

// workerMaxInputBytes bounds one request a CLI sends to an external server route.
const workerMaxInputBytes = 32 << 10

// Safe codes of a refused tool call. They are results with IsError, so the CLI sees them as tool errors.
var (
	errToolNotAllowed   = errors.New("tool_not_allowed")
	errInvalidArguments = errors.New("invalid_arguments")
)

// workerRoutes is the table of external server routes of one work session listener. Its mode is fixed when the listener
// is created: a read listener serves only the servers marked ReadOnly, and an unregistered name answers 404. Routes
// are replaced as a whole by install and removed by removeAll or closeAll; a request in flight keeps the route it began
// with. The concurrency budget of each server name belongs to the table, so it survives a replacement.
type workerRoutes struct {
	mode         string
	allowPrivate bool
	timeouts     workerTimeouts
	budgets      *workerBudgets

	mu      sync.RWMutex
	servers map[string]*workerServer
	closed  bool
}

// workerBudgets holds the concurrency slots of each server name for the life of a listener.
type workerBudgets struct {
	mu    sync.Mutex
	slots map[string]chan struct{}
}

// of returns the slots of name, creating them on the first use.
func (b *workerBudgets) of(name string) chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	ch, ok := b.slots[name]
	if !ok {
		ch = make(chan struct{}, workerMaxConcurrent)
		b.slots[name] = ch
	}
	return ch
}

// workerServer is one registered external server: its host-owned upstream client and the local SDK endpoint that
// advertises tools only. secrets are the values the CLI must never receive from this server.
type workerServer struct {
	name     string
	readOnly bool
	up       *upstream
	handler  http.Handler
	secrets  []string
}

// newWorkerRoutes returns an empty route table for a listener of the given mode.
func newWorkerRoutes(mode string, allowPrivate bool, timeouts workerTimeouts) *workerRoutes {
	return &workerRoutes{mode: mode, allowPrivate: allowPrivate, timeouts: timeouts, budgets: &workerBudgets{slots: map[string]chan struct{}{}}}
}

// install validates every server and then replaces the routes with the ones the mode admits. A refused server leaves the
// previous routes in place and closes the clients it built. It refuses a route table without a mode or after close.
func (r *workerRoutes) install(servers []ports.ExternalServer) error {
	if r.mode != orch.WorkProfileRead && r.mode != orch.WorkProfileWrite {
		return orch.ErrInvalid
	}
	r.mu.RLock()
	closed := r.closed
	r.mu.RUnlock()
	if closed {
		return orch.ErrInvalid
	}
	next := make(map[string]*workerServer, len(servers))
	seen := make(map[string]bool, len(servers))
	refuse := func(built []*workerServer) error {
		for _, ws := range built {
			ws.up.close()
		}
		return orch.ErrInvalid
	}
	var built []*workerServer
	for _, e := range servers {
		if seen[e.Name] {
			return refuse(built)
		}
		seen[e.Name] = true
		ws, err := newWorkerServer(e, r.allowPrivate, r.timeouts, r.budgets.of(e.Name))
		if err != nil {
			return refuse(built)
		}
		built = append(built, ws)
		if r.mode == orch.WorkProfileRead && !ws.readOnly {
			continue
		}
		next[ws.name] = ws
	}
	for _, ws := range built {
		if next[ws.name] != ws {
			ws.up.close()
		}
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		closeWorkerServers(next)
		return orch.ErrInvalid
	}
	prev := r.servers
	r.servers = next
	r.mu.Unlock()
	closeWorkerServers(prev)
	return nil
}

// removeAll drops every external route and closes its clients; the listener keeps serving the product server.
func (r *workerRoutes) removeAll() {
	if r == nil {
		return
	}
	r.mu.Lock()
	prev := r.servers
	r.servers = nil
	r.mu.Unlock()
	closeWorkerServers(prev)
}

// closeAll removes every route and refuses later installs; it runs when the listener closes.
func (r *workerRoutes) closeAll() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.removeAll()
}

// serve answers one request on a worker path. The bearer check has already passed on the listener. An unknown name is
// 404; an oversized or batched request is refused before the SDK sees it. The body is read under a deadline, so a
// stalled CLI cannot hold the request open; the id of the request is recorded for the size of its answer.
func (r *workerRoutes) serve(w http.ResponseWriter, req *http.Request) {
	name, ok := orch.WorkerServerNameFromPath(req.URL.Path)
	if !ok || r == nil {
		http.NotFound(w, req)
		return
	}
	r.mu.RLock()
	ws := r.servers[name]
	r.mu.RUnlock()
	if ws == nil {
		http.NotFound(w, req)
		return
	}
	if req.Method == http.MethodPost {
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Now().Add(r.timeouts.bodyBound()))
		raw, err := io.ReadAll(io.LimitReader(req.Body, workerMaxInputBytes+1))
		if err != nil {
			// The expired deadline stays: the server then discards the unread body at once and sends this answer,
			// instead of waiting for the rest of a body the CLI has stopped sending.
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		_ = rc.SetReadDeadline(time.Time{})
		if len(raw) > workerMaxInputBytes {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
		if isBatch(raw) {
			http.Error(w, `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"batch requests are refused"}}`, http.StatusBadRequest)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(raw))
		req = req.WithContext(withRequestIDLen(req.Context(), wireIDOf(raw)))
	}
	w.Header().Set("Cache-Control", "no-store")
	ws.handler.ServeHTTP(w, withRequestLife(req))
}

// isBatch reports whether a JSON-RPC body is a batch, an array, which this route refuses.
func isBatch(raw []byte) bool {
	trimmed := bytes.TrimLeft(raw, " \t\r\n")
	return len(trimmed) > 0 && trimmed[0] == '['
}

// closeWorkerServers closes the upstream clients of every server in the table.
func closeWorkerServers(servers map[string]*workerServer) {
	for _, ws := range servers {
		ws.up.close()
	}
}

// newWorkerServer validates one external server and builds its routes. slots is the concurrency budget of its name, owned
// by the listener. Every refusal is orch.ErrInvalid, and the error text names no value of the server.
func newWorkerServer(e ports.ExternalServer, allowPrivate bool, timeouts workerTimeouts, slots chan struct{}) (*workerServer, error) {
	if !orch.ValidWorkerServerName(e.Name) {
		return nil, orch.ErrInvalid
	}
	endpoint, err := validateEndpoint(e.URL, allowPrivate)
	if err != nil {
		return nil, err
	}
	headers, err := validateHeaders(e.Headers)
	if err != nil {
		return nil, err
	}
	allow, err := validateTools(e.Tools)
	if err != nil {
		return nil, err
	}
	up := newUpstream(endpoint, headers, allow, allowPrivate, timeouts.callBound(), slots)
	ws := &workerServer{name: e.Name, readOnly: e.ReadOnly, up: up, secrets: redactionForms(headers)}
	srv := newWorkerMCPServer(ws)
	ws.handler = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		Stateless:           true,
		JSONResponse:        true,
		MaxRequestBodyBytes: workerMaxInputBytes,
	})
	return ws, nil
}

// validateEndpoint accepts an https URL without user information or fragment, up to orch.MaxMCPURLBytes. Plain http is
// accepted only when allowPrivate is set, for loopback test servers.
func validateEndpoint(raw string, allowPrivate bool) (string, error) {
	if raw == "" || len(raw) > orch.MaxMCPURLBytes {
		return "", orch.ErrInvalid
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return "", orch.ErrInvalid
	}
	if u.Scheme != "https" && (!allowPrivate || u.Scheme != "http") {
		return "", orch.ErrInvalid
	}
	return raw, nil
}

// validateHeaders checks the secret headers of one server: a legal name that is not reserved for the protocol, a unique
// name, and a printable ASCII value of at most orch.MaxSecretValueBytes.
func validateHeaders(h map[string]string) ([]upstreamHeader, error) {
	if len(h) > orch.MaxMCPHeaders {
		return nil, orch.ErrInvalid
	}
	seen := make(map[string]bool, len(h))
	out := make([]upstreamHeader, 0, len(h))
	for name, value := range h {
		lower := strings.ToLower(name)
		if !validHeaderName(name) || reservedHeader(lower) || seen[lower] || !validHeaderValue(value) {
			return nil, orch.ErrInvalid
		}
		seen[lower] = true
		out = append(out, upstreamHeader{name: name, value: value})
	}
	return out, nil
}

// validHeaderName reports whether name is an HTTP token of at most orch.MaxMCPHeaderNameBytes.
func validHeaderName(name string) bool {
	if name == "" || len(name) > orch.MaxMCPHeaderNameBytes {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// reservedHeader reports whether a lowercase header name belongs to the HTTP or MCP transport and so may not be set by a
// profile.
func reservedHeader(lower string) bool {
	switch lower {
	case "host", "content-length", "content-type", "accept", "transfer-encoding", "connection", "upgrade", "te", "trailer",
		"mcp-session-id", "mcp-protocol-version":
		return true
	}
	return strings.HasPrefix(lower, "proxy-")
}

// validHeaderValue reports whether value is 1 to orch.MaxSecretValueBytes printable ASCII bytes.
func validHeaderValue(value string) bool {
	if value == "" || len(value) > orch.MaxSecretValueBytes {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < 0x20 || value[i] > 0x7e {
			return false
		}
	}
	return true
}

// validateTools checks the allow-list: at least one and at most orch.MaxMCPTools names, each legal and unique.
func validateTools(names []string) (map[string]bool, error) {
	if len(names) == 0 || len(names) > orch.MaxMCPTools {
		return nil, orch.ErrInvalid
	}
	allow := make(map[string]bool, len(names))
	for _, n := range names {
		if !orch.ValidWorkerToolName(n) || allow[n] {
			return nil, orch.ErrInvalid
		}
		allow[n] = true
	}
	return allow, nil
}

// newWorkerMCPServer builds the local SDK server of one external route. It advertises tools only, and its receiving
// middleware answers tools/list and tools/call from the upstream; every other method is method-not-found, except the
// lifecycle methods the SDK already handles.
func newWorkerMCPServer(ws *workerServer) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "breans-worker", Version: "1"}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	})
	catalog := richcheckmcp.NewCatalog()
	for name := range ws.up.allow {
		catalog.Add(name)
	}
	srv.AddReceivingMiddleware(endWithRequest, richcheckmcp.ObserveCalls("worker", catalog), func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			switch {
			case method == "tools/list":
				return ws.listTools(ctx)
			case method == "tools/call":
				call, ok := req.(*mcp.CallToolRequest)
				if !ok {
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "invalid tool call"}
				}
				return ws.callTool(ctx, call.Params)
			case method == "initialize", method == "ping", strings.HasPrefix(method, "notifications/"):
				return next(ctx, method, req)
			default:
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "method not available on this server"}
			}
		}
	})
	return srv
}

// listTools answers tools/list with the allow-listed tools of every upstream page, in one page. A request cursor is not
// used: the whole allowed list is always returned. The listing is redacted and its complete response is bounded.
func (ws *workerServer) listTools(ctx context.Context) (mcp.Result, error) {
	tools, err := ws.up.listTools(ctx)
	if err != nil {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: err.Error()}
	}
	clean, err := redactTools(ctx, tools, ws.secrets)
	if err != nil {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: unredactable(err).Error()}
	}
	res := &mcp.ListToolsResult{Tools: clean}
	raw, err := json.Marshal(res)
	if err != nil || !fitsAnswer(len(raw), requestIDLen(ctx)) {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: errUpstreamTooLarge.Error()}
	}
	return res, nil
}

// callTool forwards one tools/call when its name is on the allow-list. Arguments are an object, or absent and then {}.
// The answer of the upstream is redacted before anything else looks at it, and the complete response it makes is
// bounded with the id of the request. A refusal or an upstream failure is an error result with a safe code.
func (ws *workerServer) callTool(ctx context.Context, p *mcp.CallToolParamsRaw) (mcp.Result, error) {
	if p == nil || !ws.up.allow[p.Name] {
		return refusedCall(errToolNotAllowed), nil
	}
	args, ok := callArguments(p.Arguments)
	if !ok {
		return refusedCall(errInvalidArguments), nil
	}
	res, err := ws.up.callTool(ctx, &mcp.CallToolParams{Name: p.Name, Arguments: args})
	if err != nil {
		return refusedCall(err), nil
	}
	if res == nil {
		return refusedCall(errUpstreamUnavailable), nil
	}
	clean, err := redactResult(ctx, res, ws.secrets)
	if err != nil {
		return refusedCall(unredactable(err)), nil
	}
	raw, err := json.Marshal(clean)
	if err != nil || !fitsAnswer(len(raw), requestIDLen(ctx)) {
		return refusedCall(errUpstreamTooLarge), nil
	}
	return clean, nil
}

// unredactable returns the safe code of an answer that could not be redacted: too large to inspect, or anything else.
func unredactable(err error) error {
	if errors.Is(err, errRedactionBudget) {
		return errUpstreamTooLarge
	}
	return errUpstreamUnavailable
}

// callArguments returns the arguments of a tool call as an object. Absent, empty or null arguments become {}, so a
// readOnly tool with no inputs is called with {}; any other non-object value is refused.
func callArguments(raw json.RawMessage) (json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return json.RawMessage("{}"), true
	}
	if trimmed[0] != '{' {
		return nil, false
	}
	return json.RawMessage(trimmed), true
}

// refusedCall is the error result of a tool call. Its text is one of the safe codes only.
func refusedCall(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}}
}
