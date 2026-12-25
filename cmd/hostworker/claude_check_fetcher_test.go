package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/operations"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudeusage"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// The whole Claude path of a limit that is past 100: the usage answer, the owner's read, the check's
// windows and the Orchestrator's verdict. A share of 100.1 with a reset ahead excludes the principal;
// it is not dropped on the way into a valid check without a window.
func TestClaudeUsagePastTheLimitReachesTheVerdictAsExhausted(t *testing.T) {
	body := `{"five_hour":{"utilization":100.1,"resets_at":"2026-10-13T15:00:00Z"},"seven_day":{"utilization":3,"resets_at":"2026-10-20T00:00:00Z"}}`
	client := claudeusage.NewClient()
	client.Transport = roundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	status, windows, err := claudeCheckFetcherOver(client)(context.Background(), "tok")
	if err != nil || status != http.StatusOK || len(windows) != 2 || windows[0].ID != "five_hour" || windows[0].UsedPercent < 100 {
		t.Fatalf("status=%d windows=%+v err=%v", status, windows, err)
	}
	received := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	verdict, err := orch.JudgeCheck("claude", orch.PrincipalCheck{PrincipalID: "p", Status: orch.CheckValid, CheckedAt: received, Windows: windows}, received)
	if err != nil || verdict.Status != orch.CheckExhausted || verdict.ExcludeUntil.IsZero() || !verdict.ResetsAt.Equal(time.Date(2026, 10, 13, 15, 0, 0, 0, time.UTC)) {
		t.Fatalf("verdict: %+v err=%v", verdict, err)
	}
	// The same answer with a raw share above 100 handed straight to the judge (a host that does not
	// clamp) is just as exhausted.
	windows[0].UsedPercent = 100.1
	if raw, err := orch.JudgeCheck("claude", orch.PrincipalCheck{PrincipalID: "p", Status: orch.CheckValid, CheckedAt: received, Windows: windows}, received); err != nil || raw.Status != orch.CheckExhausted {
		t.Fatalf("raw 100.1: %+v err=%v", raw, err)
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The windows the usage owner returns (the panel's shape) are the ones the check reads: the JSON the
// wiring hands to the app keeps every field a check needs.
func TestClaudeCheckWindowsKeepTheirShapeFromTheOwnerToTheCheck(t *testing.T) {
	reset := time.Date(2026, 10, 13, 15, 0, 0, 0, time.UTC)
	minutes := 300
	raw, err := json.Marshal([]operations.Window{{ID: "five_hour", UsedPercent: 100, RemainingPercent: 0, ResetsAt: &reset, WindowMinutes: &minutes}, {ID: "seven_day", UsedPercent: 12.5}})
	if err != nil {
		t.Fatal(err)
	}
	status, windows, err := hostworker.NewClaudeFetcher(func(context.Context, string) (int, json.RawMessage, error) { return 200, raw, nil })(context.Background(), "tok")
	if err != nil || status != 200 || len(windows) != 2 {
		t.Fatalf("status=%d windows=%+v err=%v", status, windows, err)
	}
	if first := windows[0]; first.ID != "five_hour" || first.UsedPercent != 100 || first.ResetsAt == nil || !first.ResetsAt.Equal(reset) || first.WindowMinutes == nil || *first.WindowMinutes != 300 {
		t.Fatalf("first window: %+v", first)
	}
	if second := windows[1]; second.ID != "seven_day" || second.UsedPercent != 12.5 || second.ResetsAt != nil || second.WindowMinutes != nil {
		t.Fatalf("second window: %+v", second)
	}
}
