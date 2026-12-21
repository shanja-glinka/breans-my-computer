package productmcp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/netguard"
)

const (
	// workerCallTimeout bounds one upstream exchange, a call or a whole tools/list walk, reconnect included. The CLI gets
	// its answer within this bound at the latest, whatever the upstream does.
	workerCallTimeout = 30 * time.Second
	// workerBodyTimeout bounds reading the body of one request from the CLI.
	workerBodyTimeout = 10 * time.Second
	// workerMaxAnswerBytes bounds one HTTP answer of an upstream server, and so one answer returned to the CLI.
	workerMaxAnswerBytes = 1 << 20
	// workerMaxConcurrent is the number of upstream exchanges one server name runs at once, across replacements.
	workerMaxConcurrent = 4
	// workerMaxListPages and workerMaxListedTools bound the tools/list walk over the pages of one upstream server.
	workerMaxListPages   = 64
	workerMaxListedTools = 1024
)

// Safe error codes. They are the only text an upstream failure shows to the CLI: no header value, no answer body and
// no argument ever appears in them.
var (
	errUpstreamUnavailable = errors.New("upstream_unavailable")
	errUpstreamTooLarge    = errors.New("upstream_too_large")
	errBodyTooLarge        = errors.New("upstream answer too large")
)

// workerTimeouts are the two bounds of the external routes. The zero value serves production; tests shorten them.
type workerTimeouts struct {
	// call bounds one upstream exchange and so the answer the CLI gets for it.
	call time.Duration
	// body bounds reading the body of one request from the CLI.
	body time.Duration
}

// callBound returns the bound of one upstream exchange.
func (t workerTimeouts) callBound() time.Duration {
	if t.call > 0 {
		return t.call
	}
	return workerCallTimeout
}

// bodyBound returns the bound of reading one request body.
func (t workerTimeouts) bodyBound() time.Duration {
	if t.body > 0 {
		return t.body
	}
	return workerBodyTimeout
}

// upstreamHeader is one secret header of an external server. It lives in memory for the life of its route.
type upstreamHeader struct {
	name, value string
}

// upstream is the host-owned MCP client of one external server. It keeps one stateful Streamable HTTP session, starts a
// new one after a broken exchange, and offers the server no client capability, so a server-to-client request is
// refused. It reaches the server only through netguard, with no proxy from the environment, and never follows a
// redirect. Its exchanges take their slots from the budget of the server name, which the routes own: a replaced upstream
// shares the budget with its successor. An exchange admitted before close runs to its end on this upstream.
type upstream struct {
	url     string
	client  *http.Client
	timeout time.Duration
	allow   map[string]bool
	// slots is the concurrency budget of the server name.
	slots chan struct{}
	// done is closed by close; a call still waiting for a slot then fails.
	done chan struct{}
	// connect serializes session setup, so two exchanges never open two sessions.
	connect sync.Mutex

	mu     sync.Mutex
	cs     *mcp.ClientSession
	closed bool
	// active counts the exchanges that entered run and have not left it.
	active int
}

// exchangeKey carries the exchange record in the context of one upstream exchange.
type exchangeKey struct{}

// exchange records what happened on the wire during one upstream exchange. Its flags belong to that exchange alone, so a
// concurrent exchange on the same session cannot change how this one fails.
type exchange struct {
	// large is set when an answer of this exchange passed workerMaxAnswerBytes.
	large atomic.Bool
}

// exchangeOf returns the exchange a request belongs to, or nil for a request outside any exchange.
func exchangeOf(ctx context.Context) *exchange {
	ex, _ := ctx.Value(exchangeKey{}).(*exchange)
	return ex
}

// newUpstream builds the client of endpoint with its secret headers, its allow-list, its call timeout and the budget of
// its name. allowPrivate lifts the address policy for loopback test servers only; production never sets it.
func newUpstream(endpoint string, headers []upstreamHeader, allow map[string]bool, allowPrivate bool, timeout time.Duration, slots chan struct{}) *upstream {
	u := &upstream{
		url:     endpoint,
		timeout: timeout,
		allow:   allow,
		slots:   slots,
		done:    make(chan struct{}),
	}
	u.client = netguard.Client(timeout, allowPrivate)
	u.client.Transport = &upstreamTransport{next: u.client.Transport, headers: headers}
	return u
}

// listTools walks every page of the server's tools and keeps the tools on the allow-list, in the order the server gave.
// It fails with a safe code when the server breaks the protocol or lists more than the page and tool bounds allow.
func (u *upstream) listTools(ctx context.Context) ([]*mcp.Tool, error) {
	var out []*mcp.Tool
	err := u.do(ctx, func(ctx context.Context, cs *mcp.ClientSession) error {
		cursor, listed := "", 0
		for page := 0; ; page++ {
			if page == workerMaxListPages {
				return errUpstreamTooLarge
			}
			res, err := cs.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
			if err != nil {
				return err
			}
			listed += len(res.Tools)
			if listed > workerMaxListedTools {
				return errUpstreamTooLarge
			}
			for _, t := range res.Tools {
				if t != nil && u.allow[t.Name] {
					out = append(out, t)
				}
			}
			if res.NextCursor == "" {
				return nil
			}
			cursor = res.NextCursor
		}
	})
	if err != nil {
		// A failed exchange may still be running in the background and write out; its result is not read.
		return nil, err
	}
	return out, nil
}

// callTool forwards one tools/call. The caller has already checked the name against the allow-list. The result is read
// only when the exchange succeeded: a timed-out exchange may still be running and writes its result meanwhile.
func (u *upstream) callTool(ctx context.Context, params *mcp.CallToolParams) (*mcp.CallToolResult, error) {
	var res *mcp.CallToolResult
	err := u.do(ctx, func(ctx context.Context, cs *mcp.ClientSession) error {
		var err error
		res, err = cs.CallTool(ctx, params)
		return err
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// do runs one exchange under the call timeout and a slot of the server name. The answer comes at the deadline at the
// latest: the exchange runs in its own goroutine, which keeps the slot until the SDK has returned, so the calls running
// against the server stay within the budget even when the caller has stopped waiting. A call still waiting for a slot
// fails when the upstream closes. The error is nil or one of the safe codes.
func (u *upstream) do(ctx context.Context, fn func(context.Context, *mcp.ClientSession) error) error {
	ctx, cancel := context.WithTimeout(ctx, u.timeout)
	defer cancel()
	select {
	case u.slots <- struct{}{}:
	case <-u.done:
		return errUpstreamUnavailable
	case <-ctx.Done():
		return errUpstreamUnavailable
	}
	ex := &exchange{}
	ctx = context.WithValue(ctx, exchangeKey{}, ex)
	answer := make(chan error, 1)
	go func() {
		defer func() { <-u.slots }()
		answer <- u.run(ctx, ex, fn)
	}()
	select {
	case err := <-answer:
		return err
	case <-ctx.Done():
		return errUpstreamUnavailable
	}
}

// run is the body of one admitted exchange. Any failed exchange drops the session, so the next exchange reconnects: the
// SDK reports a broken transport as an error too, and a session that failed once is not trusted again.
func (u *upstream) run(ctx context.Context, ex *exchange, fn func(context.Context, *mcp.ClientSession) error) error {
	if !u.enter() {
		return errUpstreamUnavailable
	}
	defer u.leave()
	cs, err := u.session(ctx)
	if err != nil {
		return classifyUpstream(err, ex.large.Load())
	}
	err = fn(ctx, cs)
	if err == nil {
		return nil
	}
	u.drop(cs)
	return classifyUpstream(err, ex.large.Load() || errors.Is(err, errUpstreamTooLarge))
}

// classifyUpstream maps an exchange failure to a safe code. An answer over the size limit is too large; every other
// failure, including a JSON-RPC error of the server, is reported as unavailable, without its text.
func classifyUpstream(err error, large bool) error {
	if large || errors.Is(err, errUpstreamTooLarge) || errors.Is(err, errBodyTooLarge) {
		return errUpstreamTooLarge
	}
	return errUpstreamUnavailable
}

// session returns the open session of the server, dialing it when there is none. A session that finishes dialing after
// the upstream closed is closed at once.
func (u *upstream) session(ctx context.Context) (*mcp.ClientSession, error) {
	u.connect.Lock()
	defer u.connect.Unlock()
	u.mu.Lock()
	if u.closed {
		u.mu.Unlock()
		return nil, errUpstreamUnavailable
	}
	if u.cs != nil {
		cs := u.cs
		u.mu.Unlock()
		return cs, nil
	}
	u.mu.Unlock()
	cs, err := u.dial(ctx)
	if err != nil {
		return nil, err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		go func() { _ = cs.Close() }()
		return nil, errUpstreamUnavailable
	}
	u.cs = cs
	return cs, nil
}

// dial opens and initializes one session. On any failure the connection the SDK opened is closed by the owner.
func (u *upstream) dial(ctx context.Context) (*mcp.ClientSession, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "breans-host", Version: "1"}, nil)
	client.AddReceivingMiddleware(refuseServerRequests)
	tr := &ownedTransport{next: &mcp.StreamableClientTransport{
		Endpoint:             u.url,
		HTTPClient:           u.client,
		DisableStandaloneSSE: true,
	}}
	cs, err := client.Connect(ctx, tr, nil)
	if err != nil {
		tr.releaseOpened()
		return nil, err
	}
	return cs, nil
}

// enter admits one exchange unless the upstream is closed. leave ends it.
func (u *upstream) enter() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return false
	}
	u.active++
	return true
}

// leave ends one exchange and, when the upstream is closed and no exchange remains, closes the session.
func (u *upstream) leave() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.active--
	if u.closed && u.active == 0 {
		u.closeSessionLocked()
	}
}

// drop forgets cs when it is still the current session and closes it in the background; the close is bounded by the
// client timeout.
func (u *upstream) drop(cs *mcp.ClientSession) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.cs == cs {
		u.cs = nil
	}
	go func() { _ = cs.Close() }()
}

// close refuses later exchanges and fails the calls waiting for a slot. The session closes when the last admitted exchange
// has ended, so a call already running finishes on this upstream. It is safe to call more than once.
func (u *upstream) close() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return
	}
	u.closed = true
	close(u.done)
	if u.active == 0 {
		u.closeSessionLocked()
	}
}

// closeSessionLocked detaches the current session and closes it in the background. The caller holds mu.
func (u *upstream) closeSessionLocked() {
	if u.cs == nil {
		return
	}
	cs := u.cs
	u.cs = nil
	go func() { _ = cs.Close() }()
}

// refuseServerRequests is the client-side gate for the requests an upstream server sends to the host. The host offers
// no sampling, roots or elicitation, so every request except ping is answered with method-not-found; notifications
// pass to the SDK.
func refuseServerRequests(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method == "ping" || strings.HasPrefix(method, "notifications/") {
			return next(ctx, method, req)
		}
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "client capability not offered"}
	}
}

// ownedTransport hands the connection of each dial to the upstream owner. The SDK closes its session when initialization
// fails with a JSON-RPC error but not when the server answers with a protocol version the SDK does not speak, so the owner
// closes the connection itself after any failed Connect.
type ownedTransport struct {
	next mcp.Transport
	mu   sync.Mutex
	conn mcp.Connection
}

// Connect opens the connection through the wrapped transport and remembers it.
func (t *ownedTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.next.Connect(ctx)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	t.conn = conn
	t.mu.Unlock()
	return conn, nil
}

// releaseOpened closes the connection the SDK opened for a Connect that failed. The close runs in the background and is
// bounded by the client timeout.
func (t *ownedTransport) releaseOpened() {
	t.mu.Lock()
	conn := t.conn
	t.conn = nil
	t.mu.Unlock()
	if conn != nil {
		go func() { _ = conn.Close() }()
	}
}

// upstreamTransport adds the server's secret headers to each outgoing request on a clone, so the SDK's own request and
// its headers are never changed, and it caps the body of each answer at workerMaxAnswerBytes. It is the only place where
// a secret header is set; the local token of the session is never copied here.
type upstreamTransport struct {
	next    http.RoundTripper
	headers []upstreamHeader
}

// RoundTrip sends req with the secret headers and returns its answer with a size limit on the body. The limit is
// attributed to the exchange that sent the request.
func (t *upstreamTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	out := req.Clone(req.Context())
	for _, h := range t.headers {
		out.Header.Set(h.name, h.value)
	}
	resp, err := t.next.RoundTrip(out)
	if err != nil {
		return nil, err
	}
	resp.Body = &limitedBody{rc: resp.Body, max: workerMaxAnswerBytes, ex: exchangeOf(req.Context())}
	return resp, nil
}

// limitedBody reads at most max bytes of an answer. Past the limit it returns errBodyTooLarge and marks the exchange that
// the answer belongs to.
type limitedBody struct {
	rc   io.ReadCloser
	max  int64
	read int64
	ex   *exchange
	hit  bool
}

// Read returns the answer bytes up to the limit, then errBodyTooLarge.
func (b *limitedBody) Read(p []byte) (int, error) {
	if b.hit {
		return 0, errBodyTooLarge
	}
	n, err := b.rc.Read(p)
	b.read += int64(n)
	if b.read > b.max {
		b.hit = true
		if b.ex != nil {
			b.ex.large.Store(true)
		}
		return 0, errBodyTooLarge
	}
	return n, err
}

// Close closes the underlying answer body.
func (b *limitedBody) Close() error {
	return b.rc.Close()
}
