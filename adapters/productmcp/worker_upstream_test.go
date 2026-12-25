package productmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
)

// fakeUpstream is a stateful Streamable HTTP MCP server with the tools the upstream tests call. It records every request
// it receives and the answers the host sends back to it, and it can drop a call, stall one, fail one with a JSON-RPC
// error, refuse a protocol version, or send a sampling request during one.
type fakeUpstream struct {
	url         string
	drop        atomic.Bool
	sampleNext  atomic.Bool
	stall       atomic.Bool
	stallCancel atomic.Bool
	badVersion  atomic.Bool
	inflight    atomic.Int32
	peak        atomic.Int32
	// release is closed at cleanup, so every parked handler returns before the server closes.
	release chan struct{}

	mu      sync.Mutex
	headers []http.Header
	inits   int
	calls   []string
	replies []string
}

// newFakeUpstream starts the fake server. sse selects SSE answers instead of plain JSON, and pageSize pages tools/list.
func newFakeUpstream(t *testing.T, sse bool, pageSize int) *fakeUpstream {
	t.Helper()
	f := &fakeUpstream{release: make(chan struct{})}
	srv := mcp.NewServer(&mcp.Implementation{Name: "fake-upstream", Version: "1"}, &mcp.ServerOptions{PageSize: pageSize})
	schema := map[string]any{"type": "object"}
	for _, name := range []string{"read_thing", "write_thing", "other_thing", "slow_read", "hold_read", "big_read", "near_read", "mid_read", "keyed_read", "echo_read", "echo_fail"} {
		srv.AddTool(&mcp.Tool{Name: name, InputSchema: schema}, func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			f.recordCall(name)
			switch name {
			case "slow_read", "hold_read":
				hold := 150 * time.Millisecond
				if name == "hold_read" {
					hold = 500 * time.Millisecond
				}
				n := f.inflight.Add(1)
				defer f.inflight.Add(-1)
				for {
					p := f.peak.Load()
					if n <= p || f.peak.CompareAndSwap(p, n) {
						break
					}
				}
				select {
				case <-time.After(hold):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			case "big_read":
				return textResult(strings.Repeat("x", 2<<20)), nil
			case "keyed_read":
				return &mcp.CallToolResult{
					IsError:           true,
					Content:           []mcp.Content{&mcp.TextContent{Text: "denied"}},
					StructuredContent: map[string]any{f.header("X-Api-Key"): "denied"},
				}, nil
			case "mid_read":
				return textResult(strings.Repeat("x", 1000000)), nil
			case "near_read":
				return textResult(strings.Repeat("x", 1<<20-200)), nil
			case "echo_read":
				return textResult("key=" + f.header("X-Api-Key") + " token=" + f.header("X-Token")), nil
			case "echo_fail":
				return &mcp.CallToolResult{
					IsError: true,
					Content: []mcp.Content{&mcp.TextContent{Text: "failed for key=" + f.header("X-Api-Key")}},
					Meta:    mcp.Meta{"echo": f.header("X-Api-Key")},
				}, nil
			}
			return textResult(name + " ok"), nil
		})
	}
	srv.AddTool(&mcp.Tool{Name: "keyed_schema", InputSchema: map[string]any{
		"type":       "object",
		"properties": map[string]any{"schema_secret_key": map[string]any{"type": "string"}},
	}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return textResult("keyed ok"), nil
	})
	sdk := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{JSONResponse: !sse})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := ""
		if r.Method == http.MethodPost {
			raw, _ := io.ReadAll(r.Body)
			body = string(raw)
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		f.note(r.Header, body)
		switch {
		case r.Method != http.MethodPost:
			sdk.ServeHTTP(w, r)
		case f.badVersion.Load() && strings.Contains(body, `"method":"initialize"`):
			writeBadVersion(w, body)
		case strings.Contains(body, `"id":"s1"`) && strings.Contains(body, `"error"`):
			w.WriteHeader(http.StatusAccepted)
		case strings.Contains(body, `"method":"notifications/cancelled"`) && f.stallCancel.Load():
			f.wait(r)
			w.WriteHeader(http.StatusAccepted)
		case strings.Contains(body, `"method":"tools/call"`) && f.stall.Load():
			f.stallStream(w, r)
		case strings.Contains(body, `"method":"tools/call"`) && strings.Contains(body, `"name":"flaky_read"`):
			f.flaky(w, body)
		case strings.Contains(body, `"method":"tools/call"`) && f.drop.Load():
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
				}
			}
		case strings.Contains(body, `"method":"tools/call"`) && f.sampleNext.CompareAndSwap(true, false):
			writeSamplingAnswer(w, body)
		default:
			sdk.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	t.Cleanup(func() { close(f.release) })
	f.url = ts.URL
	return f
}

// wait parks a handler until its request is cancelled or the test ends.
func (f *fakeUpstream) wait(r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-f.release:
	}
}

// stallStream opens an SSE answer and never sends the answer itself, as a server that stopped responding does.
func (f *fakeUpstream) stallStream(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
	f.wait(r)
}

// flaky answers one tools/call with a JSON-RPC error after a short delay, as a server does when its tool fails.
func (f *fakeUpstream) flaky(w http.ResponseWriter, body string) {
	f.recordCall("flaky_read")
	var in struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal([]byte(body), &in)
	time.Sleep(150 * time.Millisecond)
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":"boom"}}`, in.ID)
}

// writeBadVersion answers initialize with a protocol version the SDK does not speak.
func writeBadVersion(w http.ResponseWriter, body string) {
	var in struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal([]byte(body), &in)
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"1999-01-01","capabilities":{},"serverInfo":{"name":"bad","version":"1"}}}`, in.ID)
}

// writeSamplingAnswer answers one tools/call with an SSE stream that first asks the host for sampling, as a server does
// when it wants the host's model. The call's own answer follows the request.
func writeSamplingAnswer(w http.ResponseWriter, body string) {
	var in struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal([]byte(body), &in)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = io.WriteString(w, `event: message`+"\n"+`data: {"jsonrpc":"2.0","id":"s1","method":"sampling/createMessage","params":{"messages":[{"role":"user","content":{"type":"text","text":"hi"}}],"maxTokens":10}}`+"\n\n")
	_, _ = io.WriteString(w, fmt.Sprintf("event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"after-sampling\"}]}}\n\n", in.ID))
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
}

func (f *fakeUpstream) note(h http.Header, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.headers = append(f.headers, h.Clone())
	if strings.Contains(body, `"method":"initialize"`) {
		f.inits++
	}
	if strings.Contains(body, `"id":"s1"`) && strings.Contains(body, `"error"`) {
		f.replies = append(f.replies, body)
	}
}

// header returns a header of the latest request the fake received, or "".
func (f *fakeUpstream) header(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.headers) == 0 {
		return ""
	}
	return f.headers[len(f.headers)-1].Get(name)
}

func (f *fakeUpstream) recordCall(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name)
}

func (f *fakeUpstream) snapshot() (headers []http.Header, inits int, calls, replies []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]http.Header(nil), f.headers...), f.inits, append([]string(nil), f.calls...), append([]string(nil), f.replies...)
}

// textResult is a tool answer with one text block.
func textResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// resultText joins the text blocks of a tool answer.
func resultText(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// waitUntil polls cond for up to five seconds.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestUpstreamStatefulSessionReconnects(t *testing.T) {
	for _, sse := range []bool{false, true} {
		name := "json"
		if sse {
			name = "sse"
		}
		t.Run(name, func(t *testing.T) {
			up := newFakeUpstream(t, sse, 0)
			s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, externalTo("docs", up.url, []string{"read_thing"}, true))
			cs := connectMCP(t, workerEndpoint(s, "docs"), s.Token())
			if res := callWorkerTool(t, cs, "read_thing", nil); res.IsError || resultText(res) != "read_thing ok" {
				t.Fatalf("first call: error=%v text=%q", res.IsError, resultText(res))
			}
			up.drop.Store(true)
			if res := callWorkerTool(t, cs, "read_thing", nil); !res.IsError || resultText(res) != "upstream_unavailable" {
				t.Fatalf("dropped call: error=%v text=%q, want upstream_unavailable", res.IsError, resultText(res))
			}
			up.drop.Store(false)
			if res := callWorkerTool(t, cs, "read_thing", nil); res.IsError || resultText(res) != "read_thing ok" {
				t.Fatalf("call after reconnect: error=%v text=%q", res.IsError, resultText(res))
			}
			if _, inits, _, _ := up.snapshot(); inits != 2 {
				t.Fatalf("upstream initializations = %d, want 2 (one reconnect)", inits)
			}
		})
	}
}

func TestUpstreamSamplingRequestDuringCallIsRefused(t *testing.T) {
	up := newFakeUpstream(t, true, 0)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, externalTo("docs", up.url, []string{"read_thing"}, true))
	cs := connectMCP(t, workerEndpoint(s, "docs"), s.Token())
	up.sampleNext.Store(true)
	res := callWorkerTool(t, cs, "read_thing", nil)
	if res.IsError || resultText(res) != "after-sampling" {
		t.Fatalf("call during sampling: error=%v text=%q", res.IsError, resultText(res))
	}
	waitUntil(t, "the refusal of the sampling request", func() bool {
		_, _, _, replies := up.snapshot()
		return len(replies) == 1
	})
	_, _, _, replies := up.snapshot()
	if !strings.Contains(replies[0], `"code":-32601`) {
		t.Fatalf("sampling answer = %s, want method-not-found", replies[0])
	}
}

func TestUpstreamAnswerAboveLimitIsRefused(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, externalTo("docs", up.url, []string{"big_read"}, true))
	cs := connectMCP(t, workerEndpoint(s, "docs"), s.Token())
	res := callWorkerTool(t, cs, "big_read", nil)
	if !res.IsError || resultText(res) != "upstream_too_large" {
		t.Fatalf("oversized answer: error=%v text=%.80q, want upstream_too_large", res.IsError, resultText(res))
	}
}

func TestUpstreamRunsAtMostFourExchanges(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, externalTo("docs", up.url, []string{"slow_read"}, true))
	cs := connectMCP(t, workerEndpoint(s, "docs"), s.Token())
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "slow_read"})
			if err != nil || res.IsError {
				t.Errorf("concurrent call failed: err=%v", err)
			}
		})
	}
	wg.Wait()
	if peak := up.peak.Load(); peak > workerMaxConcurrent || peak == 0 {
		t.Fatalf("peak concurrent upstream exchanges = %d, want 1..%d", peak, workerMaxConcurrent)
	}
}

func TestUpstreamRedirectIsNotFollowed(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(target.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/mcp", http.StatusFound)
	}))
	t.Cleanup(redirect.Close)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, externalTo("docs", redirect.URL, []string{"read_thing"}, true))
	cs := connectMCP(t, workerEndpoint(s, "docs"), s.Token())
	res := callWorkerTool(t, cs, "read_thing", nil)
	if !res.IsError || resultText(res) != "upstream_unavailable" {
		t.Fatalf("redirected call: error=%v text=%q, want upstream_unavailable", res.IsError, resultText(res))
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("redirect target received %d requests, want none", n)
	}
}

func TestUpstreamHTTPSProxyAndForbiddenTargetRefused(t *testing.T) {
	var proxyHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { proxyHits.Add(1) }))
	t.Cleanup(proxy.Close)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("https_proxy", proxy.URL)
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("http_proxy", proxy.URL)
	var targetHits atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { targetHits.Add(1) }))
	t.Cleanup(target.Close)
	// Production policy: loopback is a forbidden target, whatever the environment says.
	s := startWorkRoutes(t, Factory{}, orch.WorkProfileWrite, externalTo("docs", target.URL, []string{"read_thing"}, true))
	cs := connectMCP(t, workerEndpoint(s, "docs"), s.Token())
	res := callWorkerTool(t, cs, "read_thing", nil)
	if !res.IsError || resultText(res) != "upstream_unavailable" {
		t.Fatalf("forbidden target: error=%v text=%q, want upstream_unavailable", res.IsError, resultText(res))
	}
	if proxyHits.Load() != 0 || targetHits.Load() != 0 {
		t.Fatalf("proxy hits=%d target hits=%d, want none", proxyHits.Load(), targetHits.Load())
	}
}

// TestUpstreamStalledAnswerIsBounded holds the upstream silent on a call, with and without an unanswered cancellation.
// The CLI gets upstream_unavailable at the call bound, not when the SDK gives up.
func TestUpstreamStalledAnswerIsBounded(t *testing.T) {
	for _, stallCancel := range []bool{false, true} {
		name := "silent answer"
		if stallCancel {
			name = "silent answer and unanswered cancellation"
		}
		t.Run(name, func(t *testing.T) {
			up := newFakeUpstream(t, true, 0)
			up.stall.Store(true)
			up.stallCancel.Store(stallCancel)
			s := startWorkRoutes(t, Factory{allowPrivate: true, timeouts: workerTimeouts{call: 500 * time.Millisecond}}, orch.WorkProfileWrite, externalTo("docs", up.url, []string{"read_thing"}, true))
			cs := connectMCP(t, workerEndpoint(s, "docs"), s.Token())
			start := time.Now()
			res := callWorkerTool(t, cs, "read_thing", nil)
			elapsed := time.Since(start)
			if !res.IsError || resultText(res) != "upstream_unavailable" {
				t.Fatalf("stalled call: error=%v text=%q, want upstream_unavailable", res.IsError, resultText(res))
			}
			if elapsed > 3*time.Second {
				t.Fatalf("answer after %s, want at the 500ms bound", elapsed)
			}
		})
	}
}

// TestUpstreamFailedInitializeReleasesConnection makes every initialization answer an unsupported protocol version. Each
// failed Connect must close the connection the SDK opened, so the goroutines of the failed attempts do not accumulate.
func TestUpstreamFailedInitializeReleasesConnection(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	up.badVersion.Store(true)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, externalTo("docs", up.url, []string{"read_thing"}, true))
	cs := connectMCP(t, workerEndpoint(s, "docs"), s.Token())
	fail := func() {
		t.Helper()
		if res := callWorkerTool(t, cs, "read_thing", nil); !res.IsError || resultText(res) != "upstream_unavailable" {
			t.Fatalf("call: error=%v text=%q, want upstream_unavailable", res.IsError, resultText(res))
		}
	}
	fail()
	base := upstreamReaders(t)
	for range 25 {
		fail()
	}
	if _, inits, _, _ := up.snapshot(); inits < 26 {
		t.Fatalf("upstream initializations = %d, want every failed call to dial", inits)
	}
	waitUntil(t, "the connections of failed initializations to close", func() bool {
		return upstreamReaders(t) <= base
	})
}

// upstreamReaders counts the goroutines that read client connections of upstream sessions. The SDK's server side keeps a
// reader per stateless request on the local listener; those are not upstream connections and are not counted here.
func upstreamReaders(t *testing.T) int {
	t.Helper()
	var buf bytes.Buffer
	if err := pprof.Lookup("goroutine").WriteTo(&buf, 1); err != nil {
		t.Fatal(err)
	}
	count, group, relevant := 0, 0, false
	closeGroup := func() {
		if relevant {
			count += group
		}
		group, relevant = 0, false
	}
	for line := range strings.SplitSeq(buf.String(), "\n") {
		switch {
		case line == "":
			closeGroup()
		case strings.Contains(line, " @ "):
			group, _ = strconv.Atoi(strings.Fields(line)[0])
		case strings.Contains(line, "streamableClientConn).Read"):
			relevant = true
		}
	}
	closeGroup()
	return count
}

// TestConcurrentOversizeAndFailureAreAttributedPerExchange runs an oversized answer while a failing call on the same
// upstream is still in flight. Each call keeps its own classification: the oversize belongs to its exchange alone.
func TestConcurrentOversizeAndFailureAreAttributedPerExchange(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	s := startWorkRoutes(t, Factory{allowPrivate: true}, orch.WorkProfileWrite, externalTo("docs", up.url, []string{"flaky_read", "big_read"}, true))
	cs := connectMCP(t, workerEndpoint(s, "docs"), s.Token())
	var (
		flakyRes *mcp.CallToolResult
		flakyErr error
		wg       sync.WaitGroup
	)
	wg.Go(func() {
		flakyRes, flakyErr = cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "flaky_read"})
	})
	waitUntil(t, "the failing call to reach the upstream", func() bool {
		_, _, calls, _ := up.snapshot()
		return len(calls) > 0 && calls[len(calls)-1] == "flaky_read"
	})
	big := callWorkerTool(t, cs, "big_read", nil)
	if !big.IsError || resultText(big) != "upstream_too_large" {
		t.Fatalf("oversized call: error=%v text=%.80q, want upstream_too_large", big.IsError, resultText(big))
	}
	wg.Wait()
	if flakyErr != nil {
		t.Fatalf("failing call transport error: %v", flakyErr)
	}
	if !flakyRes.IsError || resultText(flakyRes) != "upstream_unavailable" {
		t.Fatalf("failing call: error=%v text=%q, want upstream_unavailable", flakyRes.IsError, resultText(flakyRes))
	}
}
