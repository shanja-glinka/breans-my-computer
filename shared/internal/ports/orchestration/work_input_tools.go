package orchestration

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/toolv1"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
)

// WorkToolQuery names one current automatic input; HostID comes from host proof.
type WorkToolQuery = producttools.WorkQuery

// WorkToolAuthority derives the actual session ACL and current input fence.
type WorkToolAuthority interface {
	AuthorizeWorkTool(context.Context, WorkToolQuery) (producttools.WorkAuthority, error)
}

// WorkToolOrigin invokes only the signed frozen Messenger origin.
type WorkToolOrigin interface {
	ReadWorkTool(context.Context, producttools.WorkAuthority, producttools.Call, *toolv1.ToolHost) (producttools.Result, error)
}

// WorkToolLink sends host-owned input proof, never a caller-supplied authority.
type WorkToolLink interface {
	ProductWorkTool(context.Context, WorkToolQuery) (producttools.Result, error)
}

// WorkToolSession supports pinned per-session transport recovery evidence.
type WorkToolSession interface {
	ToolSession
	Initialized() bool
}

// WorkToolServerFactory configures fixed tools without granting data reads on discovery.
type WorkToolServerFactory interface {
	StartWork(context.Context, string, string, func(context.Context, producttools.Call) (producttools.Result, error)) (WorkToolSession, error)
}

// WorkToolServerStarter starts a work session listener that also serves the external MCP servers of a worker profile
// on the same address and token as the product server. The listener is created once, with the access mode fixed in
// the options; external routes are then replaced with [WorkToolRouteSession.InstallExternal] and never opened on a
// second listener. Implementations are safe for concurrent use.
type WorkToolServerStarter interface {
	StartWorkServers(context.Context, WorkToolServerOptions) (WorkToolRouteSession, error)
}

// WorkToolServerOptions configures one work session listener. Address and Token restore a listener that an earlier host
// process started; empty values mean a new loopback port and a new unguessable token. Mode is required and must be
// orch.WorkProfileRead or orch.WorkProfileWrite: a read session registers only the external servers marked ReadOnly.
// Read serves the product catalog as [WorkToolServerFactory.StartWork] does. External, when set, is installed before
// the listener is returned; its header values are held in memory only.
type WorkToolServerOptions struct {
	Address  string
	Token    string
	Mode     string
	Read     func(context.Context, producttools.Call) (producttools.Result, error)
	External []ExternalServer
}

// ExternalServer is one HTTP MCP server of a worker profile after its secret headers are resolved. Tools is the
// allow-list: only these tools are listed and callable through the session listener. ReadOnly marks a server that a
// read session may use. Headers carry secret values: they are sent only to URL, never logged, never placed in a command
// line or a configuration file of the CLI.
type ExternalServer struct {
	Name     string
	URL      string
	Headers  map[string]string
	Tools    []string
	ReadOnly bool
}

// WorkToolRoutes replaces the external MCP routes of a work session listener. InstallExternal replaces every external
// route with the given servers, filtered by the mode the listener was started with; it refuses a listener started
// without a mode and a server that does not validate, and it leaves the previous routes in place when it refuses.
// CloseExternal removes all external routes at once; the product server on /mcp stays up.
type WorkToolRoutes interface {
	InstallExternal(context.Context, []ExternalServer) error
	CloseExternal()
}

// WorkToolRouteSession is a work session listener that also serves external MCP servers: the session and its route
// control, composed of the two narrow ports. Closing the session closes the external routes too.
type WorkToolRouteSession interface {
	WorkToolSession
	WorkToolRoutes
}
