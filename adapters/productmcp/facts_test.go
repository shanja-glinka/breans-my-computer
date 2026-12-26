package productmcp

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
)

// TestFactsListenerBindsQuotesToReadPages checks the catalogue, caching and the authoritative quote.
func TestFactsListenerBindsQuotesToReadPages(t *testing.T) {
	var reads atomic.Int32
	const original = "A rate of 20% — “today”"
	s, err := (Factory{}).StartFacts(t.Context(), func(_ context.Context, _ string) (string, string, string, error) {
		reads.Add(1)
		return "Rule", "https://example.org/final", strings.Repeat("K", 7000) + original, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	cs := connectMCP(t, s.Address(), s.Token())
	list, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
		if tool.Name != producttools.OpReadPage && tool.Name != producttools.OpCite {
			continue
		}
		hints := tool.Annotations
		page := tool.Name == producttools.OpReadPage
		if hints == nil || hints.DestructiveHint == nil || *hints.DestructiveHint ||
			hints.OpenWorldHint == nil || *hints.OpenWorldHint != page || hints.ReadOnlyHint != page ||
			hints.IdempotentHint != (tool.Name == producttools.OpCite) {
			t.Fatalf("%s: unexpected hints %+v", tool.Name, hints)
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"cite", "read_page", "rich_check"}) {
		t.Fatal(names)
	}
	for _, find := range []string{"", "rate"} {
		res := callWorkerTool(t, cs, "read_page", map[string]any{"url": "https://example.org", "find": find})
		if res.IsError || strings.Contains(res.Content[0].(*mcp.TextContent).Text, "20%") != (find != "") {
			t.Fatal(res)
		}
	}
	for _, c := range []struct {
		id, quote string
		bad       bool
	}{{"p2", original, true}, {"p1", "A rate of 10% today", true}, {"p1", `a RATE of 20% - "today"`, false}, {"p1", original, false}} {
		res := callWorkerTool(t, cs, "cite", map[string]any{"page": c.id, "quote": c.quote})
		if res.IsError != c.bad || !c.bad && !strings.Contains(res.Content[0].(*mcp.TextContent).Text, `"s1"`) {
			t.Fatalf("%+v: %+v", c, res)
		}
	}
	report := s.Report()
	report.Web = producttools.WebPagesOnly
	if reads.Load() != 1 || !report.Foreign || !report.Valid() || len(report.Sources) != 1 || report.Sources[0].Quote != original || report.Sources[0].URL != "https://example.org/final" {
		t.Fatal(report)
	}
}

// TestFactJournalLimits counts refusals as calls and cached lookups as no extra page.
func TestFactJournalLimits(t *testing.T) {
	j := factJournal{pages: map[string]*readPage{}, read: func(_ context.Context, address string) (string, string, string, error) {
		return "", address, "A rate of twenty percent.", nil
	}}
	for i := range producttools.MaxPagesPerTurn {
		if _, msg := j.open(t.Context(), pageArgs{URL: fmt.Sprintf("https://example.org/%d", i)}); msg != "" {
			t.Fatal(msg)
		}
	}
	if _, msg := j.open(t.Context(), pageArgs{URL: "https://example.org/extra"}); msg == "" {
		t.Fatal("extra page")
	}
	for j.calls < producttools.MaxPageCalls {
		if _, msg := j.open(t.Context(), pageArgs{URL: "https://example.org/0"}); msg != "" {
			t.Fatal(msg)
		}
	}
	if _, msg := j.cite(citeArgs{"p1", "A rate of twenty percent."}); msg == "" {
		t.Fatal("extra call")
	}
}
