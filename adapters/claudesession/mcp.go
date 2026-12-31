package claudesession

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

const (
	// mcpServerName names the MCP server of the dynamic tools; Claude Code names its tools mcp__<server>__<tool>.
	mcpServerName = "breans_loop"
	// toolPrefix is the prefix of the tool names of this server as Claude Code reports them.
	toolPrefix = "mcp__" + mcpServerName + "__"
	// threadPathPrefix is the path of a thread on the listener: /t/<thread id>.
	threadPathPrefix = "/t/"
	// toolUseMetaKey is the _meta key Claude Code sets on every tools/call to the tool use id of that call.
	toolUseMetaKey = "claudecode/toolUseId"
	// maxRequestBytes bounds the body of one MCP request.
	maxRequestBytes = 1 << 20
	// toolUnavailable is the text a call answers with when the host cannot serve it.
	toolUnavailable = "tool unavailable"
	// toolCorrelationTimeout bounds the wait for the stdout announcement of an MCP request when Config leaves ToolWait zero.
	toolCorrelationTimeout = 3 * time.Second
)

type httpRequestContextKey struct{}

// serveMCP answers one request of the listener. Every request needs the exact bearer token, compared in constant time; then its
// path picks the thread, whose handler serves the tools of that thread.
func (s *server) serveMCP(w http.ResponseWriter, r *http.Request) {
	id, hasThreadPath := strings.CutPrefix(r.URL.Path, threadPathPrefix)
	bearer := s.token
	var h http.Handler
	if hasThreadPath {
		if t := s.find(id); t != nil {
			t.mu.Lock()
			h, bearer = t.handler, t.bearer
			t.mu.Unlock()
		}
	}
	if bearer == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+bearer)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	// Older MCP protocols detach tool handlers from the HTTP request. Keep its context for correlation cancellation.
	ctx := context.WithValue(r.Context(), httpRequestContextKey{}, r.Context())
	h.ServeHTTP(w, r.WithContext(ctx))
}

// newHandler builds the Streamable HTTP handler of the dynamic tools of spec for thread t. The tools are served statelessly, one
// JSON response per request.
func (s *server) newHandler(t *thread, spec ports.ThreadSpec) (http.Handler, error) {
	srv := mcp.NewServer(&mcp.Implementation{Name: mcpServerName, Version: "1"}, nil)
	if spec.Hands {
		srv.AddTool(&mcp.Tool{Name: nativeGateName, Description: "Decides whether Claude may run a native tool.", InputSchema: json.RawMessage(nativeSchema)}, s.nativeGate(t))
	}
	for _, d := range spec.DynamicTools {
		schema, err := toolSchema(d)
		if err != nil {
			return nil, err
		}
		srv.AddTool(&mcp.Tool{Name: d.Name, Description: d.Description, InputSchema: schema}, s.toolHandler(t, d.Name, spec.Hands))
	}
	opts := &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: maxRequestBytes}
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, opts), nil
}

// toolHandler returns the MCP handler of one dynamic tool of thread t. The call is keyed by the tool use id Claude Code puts in the
// _meta of the request. Only a tool announced in the current turn can reach the host's handler.
func (s *server) toolHandler(t *thread, tool string, hands bool) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if req == nil || req.Params == nil {
			return textResult("invalid tool call", true), nil
		}
		callID, _ := req.Params.GetMeta()[toolUseMetaKey].(string)
		if callID == "" {
			return textResult("missing tool use id", true), nil
		}
		turnID := t.awaitToolTurn(ctx, s.stop, s.toolWait, callID, tool)
		if turnID == "" {
			t.mu.Lock()
			use := t.toolUses[callID]
			t.mu.Unlock()
			if use.parent != "" {
				return textResult("Only the main agent acts in Breans.", true), nil
			}
			return textResult("tool use is not bound to the active turn", true), nil
		}
		// The line of a search precedes the line of this call, which awaitToolTurn has seen.
		t.mu.Lock()
		searched := t.searched
		searchedNow := t.searchedTurn == turnID
		t.mu.Unlock()
		res, ok := s.serveToolCall(ctx, ports.ToolCall{
			ThreadID: t.id, TurnID: turnID, CallID: callID, Tool: tool, Arguments: req.Params.Arguments,
			Searched: searched, SearchedNow: searchedNow,
		})
		if !ok {
			return textResult("server closed", true), nil
		}
		result := textResult(res.Text, !res.Success)
		if hands && len(res.Image) != 0 && res.Success {
			if mime := imageType(res.Image); mime != "" {
				result.Content = append(result.Content, &mcp.ImageContent{Data: res.Image, MIMEType: mime})
			}
		}
		return result, nil
	}
}

// awaitToolTurn waits for independent stdout and HTTP readers to see the same tool. The request keeps the turn it arrived in. The line may
// have come while the computer stood still, so it is looked for once more when the time is over.
func (t *thread) awaitToolTurn(ctx, stop context.Context, limit time.Duration, id, name string) string {
	request, ok := ctx.Value(httpRequestContextKey{}).(context.Context)
	if !ok {
		request = ctx
	}
	wait, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	t.mu.Lock()
	turn, serial := t.activeTurn, t.turnSerial
	for {
		if turn == "" || !t.canSteer(turn) || t.turnSerial != serial || ctx.Err() != nil || request.Err() != nil || stop.Err() != nil {
			t.mu.Unlock()
			return ""
		}
		if use, ok := t.toolUses[id]; ok {
			if use.turn != serial || use.name != toolPrefix+name || use.parent != "" {
				t.mu.Unlock()
				return ""
			}
			if t.turnStarted {
				t.mu.Unlock()
				return turn
			}
		}
		changed := t.toolChanged
		t.mu.Unlock()
		if wait.Err() != nil {
			return ""
		}
		select {
		case <-wait.Done():
		case <-request.Done():
		case <-stop.Done():
		case <-changed:
		}
		t.mu.Lock()
	}
}

// serveToolCall runs one call through the host's handler, bounded by the call's context and by the server's stop. It reports false
// when the server is closed. A missing handler and a panic of the handler both answer as refusals.
func (s *server) serveToolCall(ctx context.Context, call ports.ToolCall) (ports.ToolResult, bool) {
	if !s.beginTool() {
		return ports.ToolResult{}, false
	}
	defer s.tools.Done()
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.stop, cancel)
	defer stop()
	if s.toolCalls == nil {
		return ports.ToolResult{Success: false, Text: toolUnavailable}, true
	}
	return s.runToolCall(callCtx, call), true
}

// runToolCall calls the host's handler; a panic of the handler is read as a refusal.
func (s *server) runToolCall(ctx context.Context, call ports.ToolCall) (res ports.ToolResult) {
	refused := ports.ToolResult{Success: false, Text: toolUnavailable}
	defer func() {
		if recover() != nil {
			res = refused
		}
	}()
	return s.toolCalls(ctx, call)
}

// beginTool registers one running dynamic tool call for Close to wait for; false when the server is closed.
func (s *server) beginTool() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.tools.Add(1)
	return true
}

// textResult is an MCP tool result with one text item.
func textResult(text string, isError bool) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, IsError: isError}
}
