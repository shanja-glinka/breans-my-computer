package productmcp

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// redactString is redactText for tests that need no context.
func redactString(s string, secrets []string) string {
	out, err := redactText(context.Background(), s, secrets)
	if err != nil {
		return "redaction error: " + err.Error()
	}
	return out
}

// redactTree is redactJSON for tests that need no context; a failure comes back as nil.
func redactTree(v any, secrets []string) any {
	out, err := redactJSON(context.Background(), v, secrets)
	if err != nil {
		return nil
	}
	return out
}

// startToolsUpstream serves tools of the given names, each answering "<name> ok", and returns its URL.
func startToolsUpstream(t *testing.T, names ...string) string {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "tools-upstream", Version: "1"}, nil)
	for _, name := range names {
		srv.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return textResult(name + " ok"), nil
		})
	}
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{JSONResponse: true}))
	t.Cleanup(ts.Close)
	return ts.URL
}

// countdownContext reports an error from Err on its n-th call, as a context that ends while a long loop runs.
type countdownContext struct {
	context.Context
	calls, n int
}

func (c *countdownContext) Err() error {
	c.calls++
	if c.calls >= c.n {
		return context.Canceled
	}
	return nil
}

// denseAnswer is an array of n string values that each hold the secret once, about 24 bytes each.
func denseAnswer(n int) []any {
	v := make([]any, n)
	for i := range v {
		v[i] = testSecret + "x"
	}
	return v
}

// best returns the shortest of three runs of f.
func best(f func()) time.Duration {
	shortest := time.Duration(1 << 62)
	for range 3 {
		start := time.Now()
		f()
		shortest = min(shortest, time.Since(start))
	}
	return shortest
}

// TestDenseAnswerIsRedactedInLinearWork is the answer of an upstream that holds the secret in each of 40 000 values (about
// 960 KB). Laying each match over every value made that quadratic, 1.6 billion steps. The time is compared with that of an
// answer of the same size without a match, so the check holds on a loaded machine: linear work is within a small factor
// of one pass, quadratic work is a hundred times it.
func TestDenseAnswerIsRedactedInLinearWork(t *testing.T) {
	forms := formsOf(testSecret)
	const n = 40000
	plain := make([]any, n)
	for i := range plain {
		plain[i] = strings.Repeat("y", len(testSecret)+1)
	}
	baseline := best(func() { _, _ = redactJSON(context.Background(), plain, forms) })
	var out any
	dense := best(func() {
		out, _ = redactJSON(context.Background(), denseAnswer(n), forms)
	})
	list, ok := out.([]any)
	if !ok || len(list) != n {
		t.Fatalf("answer: %T", out)
	}
	for _, x := range list {
		if x != redactedMark+"x" {
			t.Fatalf("value %q", x)
		}
	}
	if dense > 40*baseline+50*time.Millisecond {
		t.Fatalf("dense answer took %v, the answer of the same size without a match %v", dense, baseline)
	}
}

// TestRedactionStopsWithItsContext has the context end while the search runs and while the matches are laid out.
func TestRedactionStopsWithItsContext(t *testing.T) {
	forms := formsOf(testSecret)
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := redactJSON(ended, denseAnswer(100), forms); !errors.Is(err, context.Canceled) {
		t.Fatalf("an ended context: %v", err)
	}
	if _, err := redactText(ended, strings.Repeat(testSecret, 100), forms); !errors.Is(err, context.Canceled) {
		t.Fatalf("an ended context on a text: %v", err)
	}
	// The context ends in the middle of the matches of one form: the loop looks at it every pollEvery matches.
	mid := &countdownContext{Context: context.Background(), n: 3}
	if _, err := redactText(mid, strings.Repeat(testSecret, 20*pollEvery), []string{testSecret}); !errors.Is(err, context.Canceled) {
		t.Fatalf("a context that ends during the search: %v", err)
	}
	res := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: testSecret}}}
	if _, err := redactResult(ended, res, forms); !errors.Is(err, context.Canceled) {
		t.Fatalf("an ended context on an answer: %v", err)
	}
}

// TestAnswerBeyondTheRedactionBudgetIsRefused refuses, whole, an answer with more matches or more text than is inspected.
func TestAnswerBeyondTheRedactionBudgetIsRefused(t *testing.T) {
	forms := formsOf("abcdef")
	if _, err := redactText(context.Background(), strings.Repeat("abcdef", maxRedactSpans+1), forms); !errors.Is(err, errRedactionBudget) {
		t.Fatalf("too many matches: %v", err)
	}
	if _, err := redactJSON(context.Background(), []any{strings.Repeat("abcdef", maxRedactSpans+1)}, forms); !errors.Is(err, errRedactionBudget) {
		t.Fatalf("too many matches in a value: %v", err)
	}
	big := strings.Repeat("z", maxRedactText/2+1)
	if _, err := redactJSON(context.Background(), []any{big, big}, forms); !errors.Is(err, errRedactionBudget) {
		t.Fatalf("too much text: %v", err)
	}
	if _, err := redactJSON(context.Background(), []any{strings.Repeat("abcdef", maxRedactSpans)}, forms); err != nil {
		t.Fatalf("the largest accepted answer: %v", err)
	}
	if got := unredactable(errRedactionBudget); !errors.Is(got, errUpstreamTooLarge) {
		t.Fatalf("code of a refused budget: %v", got)
	}
}

// TestSecretAcrossToolNamesDoesNotRenameTools has a secret that lies across the names of two listed tools. Masking it in
// the grouped names would offer the CLI the name "[redacted]" for both; the tools are left out instead, and each name that is
// offered is the name the CLI can call.
func TestSecretAcrossToolNamesDoesNotRenameTools(t *testing.T) {
	forms := formsOf("alpha_toolbeta_tool")
	schema := map[string]any{"type": "object"}
	tools := []*mcp.Tool{
		{Name: "alpha_tool", InputSchema: schema},
		{Name: "beta_tool", InputSchema: schema},
		{Name: "gamma_tool", InputSchema: schema},
	}
	got, err := redactTools(context.Background(), tools, forms)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range got {
		names = append(names, tool.Name)
	}
	if want := []string{"gamma_tool"}; !slices.Equal(names, want) {
		t.Fatalf("listed %v, want %v", names, want)
	}
	// Left alone when nothing is split.
	if got, err := redactTools(context.Background(), tools[:1], forms); err != nil || len(got) != 1 || got[0].Name != "alpha_tool" {
		t.Fatalf("a single tool: %v %v", got, err)
	}
}

// TestListedToolNamesStayCallable runs the route: with the secret across two names the listing offers only names that the
// route forwards.
func TestListedToolNamesStayCallable(t *testing.T) {
	names := []string{"alpha_tool", "beta_tool", "gamma_tool"}
	url := startToolsUpstream(t, names...)
	e := externalTo("docs", url, names, true)
	e.Headers = map[string]string{"X-Api-Key": "alpha_toolbeta_tool"}
	ws, err := newWorkerServer(e, true, workerTimeouts{}, make(chan struct{}, workerMaxConcurrent))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ws.up.close)
	res, err := ws.listTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	listed := res.(*mcp.ListToolsResult).Tools
	if len(listed) != 1 || listed[0].Name != "gamma_tool" {
		t.Fatalf("listing: %d tools", len(listed))
	}
	for _, tool := range listed {
		out, err := ws.callTool(context.Background(), &mcp.CallToolParamsRaw{Name: tool.Name})
		if err != nil {
			t.Fatal(err)
		}
		if text := resultText(out.(*mcp.CallToolResult)); text != tool.Name+" ok" {
			t.Fatalf("call of the listed %q answered %q", tool.Name, text)
		}
	}
}

// TestEmbeddedBase64OfTheShortestSecret is the boundary of the embedded base64 coverage: a secret of minEncodedSecret
// bytes is found at each of the three offsets in a longer base64 text, at every tail, in all four encodings.
func TestEmbeddedBase64OfTheShortestSecret(t *testing.T) {
	encodings := map[string]*base64.Encoding{
		"std": base64.StdEncoding, "std raw": base64.RawStdEncoding, "url": base64.URLEncoding, "url raw": base64.RawURLEncoding,
	}
	secrets := []string{"abcdef", "??>>~~", "a-b_c+", "Zz9/Yy"}
	for L := minEncodedSecret; L <= 30; L++ {
		secrets = append(secrets, strings.Repeat("Qz9-x/", 6)[:L])
	}
	for _, secret := range secrets {
		forms := formsOf(secret)
		for name, enc := range encodings {
			for k := range 3 {
				for tail := range 4 {
					raw := strings.Repeat("u", k) + secret + strings.Repeat("y", tail)
					text := enc.EncodeToString([]byte(raw))
					if got := redactString(text, forms); !strings.Contains(got, redactedMark) {
						t.Fatalf("%s: %q at offset %d tail %d: %q not masked", name, secret, k, tail, text)
					}
				}
			}
		}
	}
	// The example of the review: "abcdef" inside "xabcdefy".
	if got := redactString("eGFiY2RlZnk=", formsOf("abcdef")); !strings.Contains(got, redactedMark) {
		t.Fatalf("xabcdefy: %q", got)
	}
}

// TestShortestSecretFragmentsStayAboveTheFloor requires every searched form to be at least minFragment long and the
// shortest secret to keep a fragment at each offset, so the floor is the length the offsets leave, not a guess.
func TestShortestSecretFragmentsStayAboveTheFloor(t *testing.T) {
	for _, f := range base64Forms("abcdef") {
		if len(f) < minFragment {
			t.Fatalf("form %q is below minFragment %d", f, minFragment)
		}
	}
	for _, f := range formsOf("abcdef") {
		if len(f) < minFragment && f != "abcdef" {
			t.Fatalf("form %q is below minFragment", f)
		}
	}
	// Ordinary text is not masked by the forms of a short secret.
	forms := formsOf("abcdef")
	for _, text := range []string{
		"The quick brown fox jumps over the lazy dog", "550e8400-e29b-41d4-a716-446655440000", "eyJhbGciOiJIUzI1NiJ9", "ABCDEFGHIJKLMNOP",
	} {
		if got := redactString(text, forms); got != text {
			t.Fatalf("ordinary text %q masked: %q", text, got)
		}
	}
	// Below the floor the value is masked as it is only.
	if forms := formsOf("abcde"); len(forms) != 1 {
		t.Fatalf("a 5-byte secret got forms %v", forms)
	}
}
