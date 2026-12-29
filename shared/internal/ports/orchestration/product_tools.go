package orchestration

import (
	"context"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/toolv1"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
)

// ToolQuery binds a typed call to the host's proved current assignment.
type ToolQuery struct {
	HostID, AttemptID string
	Fence             int64
	Call              producttools.Call
}

// ToolAuthority derives the sole admitted permit from the current assignment.
type ToolAuthority interface {
	AuthorizeTool(context.Context, ToolQuery) (PermitRequest, error)
}

// ToolOrigin calls the source owner through the independently signed pair.
type ToolOrigin interface {
	ReadOriginTool(context.Context, PermitRequest, producttools.Call, *toolv1.ToolHost) (producttools.Result, error)
}

// ToolLink is the worker's private product-tool transport, distinct from model credentials.
type ToolLink interface {
	ProductTool(context.Context, string, int64, producttools.Call) (producttools.Result, error)
}

// ToolSession is an ephemeral loopback MCP server for exactly one running attempt.
type ToolSession interface {
	Address() string
	Token() string
	Close() error
}

// ToolServerFactory exposes typed product reads without service credentials.
type ToolServerFactory interface {
	Start(context.Context, func(context.Context, producttools.Call) (producttools.Result, error)) (ToolSession, error)
}

// RichCheckServerFactory starts the loopback MCP server of a turn whose policy is the check of the look of a message alone
// ([producttools.RichCheckPolicy]): the same server the product catalogue carries, in the mode that offers rich_check and nothing
// else, so it takes no read callback and never reaches an origin.
type RichCheckServerFactory interface {
	StartRichCheck(context.Context) (ToolSession, error)
}

// FactsSession is the loopback MCP server of one turn under [producttools.FactsPolicy]. It keeps the pages the turn opened and the quotes
// it proved.
type FactsSession interface {
	ToolSession
	// Report gives the sources the turn has proved so far. The host adds what it alone knows: the kind of web access and the search.
	Report() producttools.FactsReport
}

// FactsServerFactory starts the loopback MCP server of a turn under [producttools.FactsPolicy]: the check of the look of a message,
// read_page and cite, and no read of the product. The read callback opens one public page and gives its title, the address it ended at
// and its text; its error is the reason the model is told.
type FactsServerFactory interface {
	StartFacts(ctx context.Context, read func(ctx context.Context, url string) (title, finalURL, text string, err error)) (FactsSession, error)
}

// NativeToolGuard verifies current runtime readiness separately from config flags.
type NativeToolGuard interface{ NativeProductToolsReady(context.Context) error }

// ErrNativeIsolationUnavailable refuses a shared proc-exposing dispatch when
// a legacy same-UID observer remains or its namespace readiness is unknown.
var ErrNativeIsolationUnavailable = errors.New("native isolation unavailable: legacy global-proc observer or unknown namespace readiness")
