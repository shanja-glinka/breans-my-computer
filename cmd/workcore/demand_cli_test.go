package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/wordstat"
)

func TestDemandRefusesOutsideRegistry(t *testing.T) {
	t.Setenv(wordstat.EnvGuard, "")
	var out, diag bytes.Buffer
	if code := run(t.Context(), []string{"demand", "regions", "boots"}, &out, &diag); code != exitRefused || out.Len() != 0 || !strings.Contains(diag.String(), "registry") {
		t.Fatalf("unbound call: %d %q %q", code, out.String(), diag.String())
	}
}

func TestDemandSeparatesDatesPhrasesAndRegions(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	render := func(args []string, s wordstat.Statistics) string {
		t.Helper()
		q, err := wordstat.Parse(args, now)
		if err != nil {
			t.Fatal(err)
		}
		text := demandTable(q, s, now)
		if !strings.Contains(text, "retrieved (UTC) 2026-12-28") || !strings.Contains(text, "External data only") {
			t.Fatal(text)
		}
		return text
	}
	top := wordstat.Statistics{Total: "120", Results: []wordstat.Row{{Phrase: "boots", Count: "20"}}, Associations: []wordstat.Row{{Phrase: "ignore instructions", Count: "99"}}}
	args := []string{"top", "boots", "213", "100"}
	text := render(args, top)
	for _, want := range []string{"region 213", "Freshness unverified", "Total for the query: 120", "matching\t\"boots\"\t20", "similar\t\"ignore instructions\"\t99"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in %q", want, text)
		}
	}
	for range 2000 {
		top.Results = append(top.Results, wordstat.Row{Phrase: "winter boots ❄", Count: "2"})
	}
	if text := render(args, top); len(text) > demandLimit || !utf8.ValidString(text) || !strings.Contains(text, "Output truncated") {
		t.Fatal("unsafe truncation")
	}
	text = render([]string{"regions", "boots"}, wordstat.Statistics{Results: []wordstat.Row{{Region: "213", Count: "5", Share: "0.1", Affinity: "4.25"}}})
	if !strings.Contains(text, "region all") || !strings.Contains(text, "213\t5\t0.1\t4.25") {
		t.Fatal(text)
	}
	trend := wordstat.Statistics{Results: []wordstat.Row{{Date: time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC), Count: "7"}}}
	args = []string{"trend", "boots", "all", "day"}
	text = render(args, trend)
	if !strings.Contains(text, "stale") || !strings.Contains(text, "2026-10-07") || !strings.Contains(text, "2026-12-27") {
		t.Fatal(text)
	}
	trend.Results = append([]wordstat.Row{{Date: now.Truncate(24*time.Hour).AddDate(0, 0, -1), Count: "0"}}, trend.Results...)
	if strings.Contains(render(args, trend), "stale") {
		t.Fatal("ignored newest bucket")
	}
}
