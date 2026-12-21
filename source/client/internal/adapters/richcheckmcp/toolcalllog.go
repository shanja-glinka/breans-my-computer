package richcheckmcp

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/logging"
)

// EventAgentToolCall is the stable log event of one call of a product tool by an agent (docs/observability/conventions/logging.md).
// Every MCP server the host starts for an agent (the product catalogue of a chat, a discussion or a session, the participant skills
// of Work, the tools of a personal role, the external servers of a worker, the help of a computer) writes it from one place,
// [ObserveCalls], so a live check can prove from the log alone that an agent called a tool such as rich_check.
const EventAgentToolCall = "agent_tool_call"

// Outcomes of a call, the values of the field outcome.
const (
	// OutcomeOK is a call that the tool answered without the error flag.
	OutcomeOK = "ok"
	// OutcomeRefused is a call that the tool answered with the error flag: a refusal, a spent budget, arguments that do not
	// match the schema.
	OutcomeRefused = "refused"
	// OutcomeError is a call that ended in a protocol error (an unknown tool, a failed handler), with no result.
	OutcomeError = "error"
)

// maxLoggedToolName bounds the name of a tool in a record.
const maxLoggedToolName = 64

// UnknownTool is the value of the field tool for a call of a name the server does not serve: the name an agent asked for when
// there is no such tool is the agent's own text, and no record of the product carries it (docs/observability/conventions/logging.md).
const UnknownTool = "unknown"

// Catalog is the set of names of the tools one server serves. A record names a tool only when the catalog of its surface holds the name;
// any other name is [UnknownTool]. A server fills its catalog where it registers its tools, before it serves a call.
type Catalog struct {
	mu    sync.RWMutex
	names map[string]struct{}
}

// NewCatalog returns a catalog of the given names.
func NewCatalog(names ...string) *Catalog {
	c := &Catalog{names: make(map[string]struct{}, len(names))}
	c.Add(names...)
	return c
}

// Add puts names in the catalog.
func (c *Catalog) Add(names ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, n := range names {
		c.names[n] = struct{}{}
	}
}

// loggedName is the name of a tool of this catalog as a record writes it, or [UnknownTool]; a nil catalog knows no tool.
func (c *Catalog) loggedName(name string) string {
	if c == nil {
		return UnknownTool
	}
	c.mu.RLock()
	_, ok := c.names[name]
	c.mu.RUnlock()
	if !ok {
		return UnknownTool
	}
	return loggedToolName(name)
}

// callNote carries what a tool says about its own call to the middleware that logs it.
type callNote struct {
	issuesSet atomic.Bool
	issues    atomic.Int64
}

type callNoteKey struct{}

// noteIssues says how many things to correct the check found; the record of the call carries the count (never the message).
func noteIssues(ctx context.Context, n int) {
	if note, ok := ctx.Value(callNoteKey{}).(*callNote); ok {
		note.issues.Store(int64(n))
		note.issuesSet.Store(true)
	}
}

// ObserveCalls returns the receiving middleware that writes one INFO record, event agent_tool_call, for every tools/call of the
// server: the surface it serves, the tool (its name when the catalog of the surface holds it, else [UnknownTool]), the outcome (ok, refused, error) and durationMs, and for rich_check issueCount, the number
// of problems of the format it found. The record is a closed projection: no argument, message text or result text. The correlation
// fields (requestId, traceId) come from the context of the call. It is added after the middleware that ties the call to its HTTP
// request, and writes with the default logger of the process, which the process sets at start.
func ObserveCalls(surface string, catalog *Catalog) func(mcp.MethodHandler) mcp.MethodHandler {
	return ObserveCallsWith(surface, catalog, nil)
}

// ObserveCallsWith is [ObserveCalls] with the logger given; nil means the default logger at the time of the call.
func ObserveCallsWith(surface string, catalog *Catalog, logger *slog.Logger) func(mcp.MethodHandler) mcp.MethodHandler {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			call, ok := req.(*mcp.CallToolRequest)
			if method != "tools/call" || !ok || call == nil || call.Params == nil {
				return next(ctx, method, req)
			}
			note := &callNote{}
			started := time.Now()
			result, err := next(context.WithValue(ctx, callNoteKey{}, note), method, req)
			outcome := OutcomeOK
			if r, ok := result.(*mcp.CallToolResult); ok && r != nil && r.IsError {
				outcome = OutcomeRefused
			}
			if err != nil {
				outcome = OutcomeError
			}
			attrs := []slog.Attr{
				logging.Event(EventAgentToolCall),
				slog.String("surface", surface),
				slog.String("tool", catalog.loggedName(call.Params.Name)),
				slog.String("outcome", outcome),
				slog.Float64("durationMs", float64(time.Since(started).Microseconds())/1000),
			}
			if note.issuesSet.Load() {
				attrs = append(attrs, slog.Int("issueCount", int(note.issues.Load())))
			}
			log := logger
			if log == nil {
				log = slog.Default()
			}
			log.LogAttrs(ctx, slog.LevelInfo, "agent tool call", attrs...)
			return result, err
		}
	}
}

// loggedToolName keeps the letters, digits and the separators a tool name has, and the first maxLoggedToolName of them. It is a second
// bound on a name the catalog already holds, never the way a name an agent chose reaches a record.
func loggedToolName(name string) string {
	var b strings.Builder
	for _, r := range name {
		if b.Len() >= maxLoggedToolName {
			break
		}
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-', r == '.', r == ':':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}
