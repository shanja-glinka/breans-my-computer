// Package telegrammcp serves the Telegram tools of Breans — My Computer as one attempt-scoped loopback MCP server named breans_telegram.
// The server checks the bearer token of the attempt and gives every call its action key; the answer comes from the Service.
package telegrammcp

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
)

// maxRequestBytes bounds one MCP request: the largest text of a message and the arguments around it.
const maxRequestBytes = 64 << 10

// Factory starts one fresh authenticated Telegram tool server per attempt.
type Factory struct{}

var _ ports.TelegramToolServerFactory = Factory{}

// session is one running server: its loopback address, its bearer token and the means to stop it.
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

// Start opens a loopback-only listener with a random bearer token and exactly the named tools. Every call is answered by svc with the
// scope actionScope; the write identity derives from the scope and the arguments, not from any call id. An empty list, a repeated or unknown tool name, an empty scope or a nil
// service refuses the start before any listener opens.
func (Factory) Start(ctx context.Context, tools []string, actionScope string, svc ports.TelegramToolService) (ports.ToolSession, error) {
	if ctx == nil || svc == nil || actionScope == "" || !validTools(tools) {
		return nil, errors.New("telegram tools are unavailable")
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
	handler := telegramServer(slices.Clone(tools), actionScope, svc)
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

// validTools reports whether names is a non-empty list of Telegram tools, each named once.
func validTools(names []string) bool {
	if len(names) == 0 {
		return false
	}
	known := ports.TelegramToolNames()
	for i, name := range names {
		if !slices.Contains(known, name) || slices.Contains(names[:i], name) {
			return false
		}
	}
	return true
}

// telegramServer offers exactly the named tools, each with the schema of the port. A call goes to svc with its action key; an
// answer the host could not give is an error the model reads, never a success.
func telegramServer(tools []string, actionScope string, svc ports.TelegramToolService) http.Handler {
	srv := mcp.NewServer(&mcp.Implementation{Name: ports.TelegramMCPName, Version: "1"}, nil)
	for _, name := range tools {
		spec, ok := ports.TelegramToolSpecOf(name)
		if !ok {
			continue
		}
		srv.AddTool(&mcp.Tool{Name: name, Description: spec.Description, InputSchema: spec.Schema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			raw, err := json.Marshal(req.Params.Arguments)
			if err != nil {
				return resultOf("the arguments are not a JSON object", true), nil
			}
			if string(raw) == "null" {
				raw = []byte("{}")
			}
			text, err := svc.Call(ctx, name, actionScope, raw)
			if err != nil {
				return resultOf(err.Error(), true), nil
			}
			return resultOf(text, false), nil
		})
	}
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: maxRequestBytes})
}

// resultOf is the MCP result of one call: the text the model reads, marked as an error when the call failed.
func resultOf(text string, isError bool) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: isError, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}
