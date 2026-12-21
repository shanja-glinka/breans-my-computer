package productmcp

import (
	"context"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// requestLifeKey carries the context of the HTTP request that a stateless MCP exchange runs in.
type requestLifeKey struct{}

// withRequestLife records the context of req in req itself. The SDK passes the values of the request context to its
// handlers but not its cancellation (go-sdk v1.7.0 and v1.8.0 propagate it only for protocol 2026-07-28), so a client
// that went away leaves its handler, its connection and its reader goroutine alive until the handler returns on its own.
func withRequestLife(req *http.Request) *http.Request {
	return req.WithContext(context.WithValue(req.Context(), requestLifeKey{}, req.Context()))
}

// endWithRequest ends the handler context when the HTTP request ends, so an abandoned exchange releases its handler,
// and with it the SDK connection of the request, at once. It must be the outermost receiving middleware.
func endWithRequest(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		life, ok := ctx.Value(requestLifeKey{}).(context.Context)
		if !ok {
			return next(ctx, method, req)
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(life, cancel)()
		return next(ctx, method, req)
	}
}
