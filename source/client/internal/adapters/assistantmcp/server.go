// Package assistantmcp serves the representative actions of one local assistant turn over an authenticated loopback Streamable HTTP
// listener (IMPL-083 phase 4 L6). A call is checked against its schema, given a fresh call id and passed to the trusted host callback; the attempt
// binding stays with the host and never appears in a tool argument.
package assistantmcp

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// maxRequestBytes bounds one request of the assistant tools: a call carries one bounded text and its affect.
const maxRequestBytes = workleasev1.MaxTextBytes + 8<<10

// toolCall is the host callback that answers one call of an assistant tool.
type toolCall = func(context.Context, ports.AssistantToolCall) (ports.AssistantToolResult, error)

// Factory starts one fresh authenticated assistant tool server per local attempt.
type Factory struct{}

var _ ports.AssistantToolServerFactory = Factory{}

type session struct {
	address  string
	token    string
	server   *http.Server
	listener net.Listener
	once     sync.Once
	closeErr error
}

// Address returns the loopback endpoint of the server.
func (s *session) Address() string { return s.address }

// Token returns the bearer token the CLI presents to the server.
func (s *session) Token() string { return s.token }

// Close stops the server and its listener once.
func (s *session) Close() error {
	s.once.Do(func() {
		s.closeErr = s.server.Close()
		_ = s.listener.Close()
	})
	if errors.Is(s.closeErr, http.ErrServerClosed) {
		return nil
	}
	return s.closeErr
}

// StartAssistant opens a loopback-only listener with a random bearer token and exactly the named tools. A name outside the four
// representative actions, an empty list or a repeated name refuses the start before any listener opens.
func (Factory) StartAssistant(ctx context.Context, tools []string, call func(context.Context, ports.AssistantToolCall) (ports.AssistantToolResult, error)) (ports.ToolSession, error) {
	if ctx == nil || call == nil || !validTools(tools) {
		return nil, errors.New("assistant tools are unavailable")
	}
	var listenerConfig net.ListenConfig
	listener, err := listenerConfig.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		_ = listener.Close()
		return nil, err
	}
	token := hex.EncodeToString(key)
	address := "http://" + listener.Addr().String() + "/mcp"
	handler := assistantServer(slices.Clone(tools), call)
	server := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/mcp" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
			w.Header().Set("Cache-Control", "no-store")
			handler.ServeHTTP(w, r)
		}),
	}
	s := &session{address: address, token: token, server: server, listener: listener}
	go func() { _ = server.Serve(listener) }()
	go func() {
		<-ctx.Done()
		_ = s.Close()
	}()
	return s, nil
}

// validTools reports whether names is a non-empty list of the representative actions, each named once.
func validTools(names []string) bool {
	if len(names) == 0 {
		return false
	}
	for i, name := range names {
		if !ports.AssistantToolSupported(name) || slices.Contains(names[:i], name) {
			return false
		}
	}
	return true
}

// assistantServer offers exactly the named tools. Each call is checked against its schema, given a fresh call id and passed to call; an
// answer the host could not give is an unknown outcome, never a success.
func assistantServer(tools []string, call toolCall) http.Handler {
	srv := mcp.NewServer(&mcp.Implementation{Name: ports.AssistantMCPName, Version: "1"}, nil)
	for _, name := range tools {
		spec := specOf(name)
		srv.AddTool(&mcp.Tool{Name: name, Description: spec.description, InputSchema: spec.schema()}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			raw, err := json.Marshal(req.Params.Arguments)
			if err != nil {
				return resultOf(refused("invalid_arguments")), nil
			}
			if string(raw) == "null" {
				raw = []byte("{}")
			}
			if checkArguments(name, raw) != nil {
				return resultOf(refused("invalid_arguments")), nil
			}
			callID, err := newCallID()
			if err != nil {
				return resultOf(unknown()), nil
			}
			result, err := call(ctx, ports.AssistantToolCall{CallID: callID, Tool: name, Arguments: raw})
			if err != nil {
				return resultOf(unknown()), nil
			}
			return resultOf(result), nil
		})
	}
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: maxRequestBytes})
}

// refused is the result of a call the server did not pass to the host.
func refused(reason string) ports.AssistantToolResult {
	return ports.AssistantToolResult{Outcome: "refused", Reason: reason}
}

// unknown is the result of a call whose answer the host did not give: the action may or may not have run.
func unknown() ports.AssistantToolResult {
	return ports.AssistantToolResult{Outcome: "unknown", Reason: "work_core_unavailable"}
}

// resultOf turns the answer of the host into the tool result: only an applied call succeeds, and anything else is an error the model reads.
func resultOf(r ports.AssistantToolResult) *mcp.CallToolResult {
	raw, _ := json.Marshal(r) // the result contains only bounded JSON primitives
	return &mcp.CallToolResult{IsError: r.Outcome != "applied", Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}
}
