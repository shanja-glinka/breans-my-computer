package productmcp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// sdkReaders counts the goroutines of the SDK that read one connection. A stateless request starts one for its own
// duration; a count that stays up after the requests are over is a leak.
func sdkReaders() int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	return strings.Count(string(buf), "jsonrpc2.(*Connection).readIncoming")
}

// deadlockGuard bounds the waits of these tests for an event that never comes. It is not a threshold: a test that passes
// never waits for it, and a loaded machine only makes the events later, not the test wrong.
const deadlockGuard = 30 * time.Second

// waitReaders waits until the number of SDK readers is at most limit and returns the last count; it returns above limit
// only when deadlockGuard ran out.
func waitReaders(limit int) int {
	deadline := time.Now().Add(deadlockGuard)
	for {
		n := sdkReaders()
		if n <= limit || time.Now().After(deadline) {
			return n
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// settledReaders returns the number of SDK readers once it has stopped falling: the readers of earlier tests and sessions
// are still closing when a test starts, and the count before the test is what remains of them.
func settledReaders() int {
	n, steady := sdkReaders(), 0
	for steady < 10 {
		time.Sleep(5 * time.Millisecond)
		if m := sdkReaders(); m < n {
			n, steady = m, 0
		} else {
			steady++
		}
	}
	return n
}

// await waits for ch to be closed or to receive, and fails the test when deadlockGuard runs out first.
func await(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(deadlockGuard):
		t.Fatalf("never happened: %s", what)
	}
}

// inFlightPost is a request of a client that can go away.
type inFlightPost struct {
	cancel context.CancelFunc
	done   chan error
}

// startPost posts body in the background. The request is made with a context the test ends with abandon.
func startPost(endpoint, token, body string) *inFlightPost {
	ctx, cancel := context.WithCancel(context.Background())
	p := &inFlightPost{cancel: cancel, done: make(chan error, 1)}
	go func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(body))
		if err != nil {
			p.done <- err
			return
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			err = errors.New("the abandoned call was answered")
		}
		p.done <- err
	}()
	return p
}

// abandon ends the request as a killed CLI does and requires that the client saw its own cancellation, which proves the
// request was sent and not answered.
func (p *inFlightPost) abandon(t *testing.T) {
	t.Helper()
	p.cancel()
	select {
	case err := <-p.done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the abandoned post ended with %v, want its own cancellation", err)
		}
	case <-time.After(deadlockGuard):
		t.Fatal("the abandoned post never returned")
	}
}

// TestStatelessPostsDoNotAccumulateReaders posts finished stateless requests to the product server and to a worker route.
// The SDK closes the connection of each when it ends, so no reader outlives its request.
func TestStatelessPostsDoNotAccumulateReaders(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, externalTo("docs", up.url, []string{"echo_read"}, true))
	// The first worker request opens the persistent upstream session, which has readers of its own.
	if status, _ := rawPostFull(t, workerEndpoint(s, "docs"), s.Token(), listToolsBody); status != http.StatusOK {
		t.Fatalf("worker status %d", status)
	}
	base := settledReaders()
	const posts = 40
	for _, endpoint := range []string{s.Address(), workerEndpoint(s, "docs")} {
		for range posts {
			if status, _ := rawPostFull(t, endpoint, s.Token(), listToolsBody); status != http.StatusOK {
				t.Fatalf("%s: status %d", endpoint, status)
			}
		}
	}
	if got := waitReaders(base); got > base {
		t.Fatalf("SDK readers after %d finished stateless posts: %d, before %d", 2*posts, got, base)
	}
}

// TestAbandonedProductCallReleasesItsConnection abandons product reads that would run until their context ends. The SDK
// does not end a handler context when the client goes away, so the listener ends it; otherwise every abandoned request
// keeps its handler, its connection and its reader goroutine. Each read reports that it started and that it left, and
// leaves only when its context ends, so the exit is the proof that the handler was released.
func TestAbandonedProductCallReleasesItsConnection(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	started := make(chan struct{}, 1)
	left := make(chan struct{}, 1)
	read := func(c context.Context, _ producttools.Call) (producttools.Result, error) {
		started <- struct{}{}
		<-c.Done()
		left <- struct{}{}
		return producttools.Result{}, c.Err()
	}
	s, err := (Factory{}).StartWork(ctx, "", "", read)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	base := settledReaders()
	const body = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_resources","arguments":{"taskId":"t","scopeDigest":"d"}}}`
	for range 30 {
		p := startPost(s.Address(), s.Token(), body)
		await(t, "the read started", started)
		p.abandon(t)
		await(t, "the read left after its client went away", left)
	}
	if got := waitReaders(base); got > base {
		t.Fatalf("SDK readers after 30 abandoned product calls: %d, before %d", got, base)
	}
}

// gatedUpstream serves one tool that reports its start and then waits until its own context ends. The context of an
// upstream call ends only when the host cancels the call, so the end is observable here. free releases every waiting
// call; the test runs it before any server closes, so a regression fails on the guard instead of hanging in cleanup.
type gatedUpstream struct {
	url      string
	started  chan struct{}
	ended    chan struct{}
	released chan struct{}
	once     sync.Once
}

// free releases the calls that still wait (test cleanup only).
func (g *gatedUpstream) free() { g.once.Do(func() { close(g.released) }) }

// startGatedUpstream starts the upstream of TestAbandonedWorkerCallReleasesItsConnection.
func startGatedUpstream(t *testing.T) *gatedUpstream {
	t.Helper()
	g := &gatedUpstream{started: make(chan struct{}, 1), ended: make(chan struct{}, 1), released: make(chan struct{})}
	srv := mcp.NewServer(&mcp.Implementation{Name: "gated-upstream", Version: "1"}, nil)
	srv.AddTool(&mcp.Tool{Name: "gate_read", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		g.started <- struct{}{}
		select {
		case <-ctx.Done():
			g.ended <- struct{}{}
			return nil, ctx.Err()
		case <-g.released:
			return nil, errors.New("released by the test cleanup")
		}
	})
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{JSONResponse: true}))
	t.Cleanup(ts.Close)
	g.url = ts.URL
	return g
}

// TestAbandonedWorkerCallReleasesItsConnection abandons calls to an upstream that never answers. The route is served by
// a server that reports when the handler of a request has returned. The call reaches the upstream, so the handler is
// running; when the client goes away the handler returns and the host cancels its call, which the upstream sees as the
// end of its own context. The call bound is an hour, so only the cancellation can release the handler. Nothing here
// depends on how long anything takes.
func TestAbandonedWorkerCallReleasesItsConnection(t *testing.T) {
	g := startGatedUpstream(t)
	routes := newWorkerRoutes(orch.WorkProfileWrite, true, workerTimeouts{call: time.Hour})
	if err := routes.install([]ports.ExternalServer{externalTo("docs", g.url, []string{"gate_read"}, true)}); err != nil {
		t.Fatal(err)
	}
	returned := make(chan struct{}, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes.serve(w, r)
		returned <- struct{}{}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(routes.closeAll)
	// Cleanups run last-in first-out: waiting upstream calls are released before any server closes.
	t.Cleanup(g.free)
	endpoint := srv.URL + orch.WorkerMCPPath("docs")
	if status, _ := rawPostFull(t, endpoint, "", listToolsBody); status != http.StatusOK {
		t.Fatalf("worker status %d", status)
	}
	await(t, "the listing returned", returned)
	const body = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"gate_read","arguments":{}}}`
	for range 5 {
		p := startPost(endpoint, "", body)
		await(t, "the call reached the upstream", g.started)
		p.abandon(t)
		await(t, "the handler returned after the client went away", returned)
		await(t, "the upstream call ended after the client went away", g.ended)
	}
}
