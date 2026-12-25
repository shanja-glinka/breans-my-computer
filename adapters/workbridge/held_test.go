package workbridge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// noStates is a state loader for the tests that never load a work.
type noStates struct{}

// Load returns an empty state for any work.
func (noStates) Load(context.Context, string) (work.State, error) { return work.State{}, nil }

// TestPollCommandsHoldsThenFallsBackOnRefusal checks design D4: the command poll asks Core to hold it, and a Core that refuses the
// wait gets the same poll again at once without it; the refusal is latched until the bridge is built again.
func TestPollCommandsHoldsThenFallsBackOnRefusal(t *testing.T) {
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, c call) {
		if _, held := c.body["waitMs"]; held {
			machinehttp.WriteError(w, wire.NewError(wire.CodeInvalidRequest, "unknown field waitMs"))
			return
		}
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.CommandsResponse{Header: wire.V1()})
	})
	b := newBridge(t, srv, noStates{})
	ctx := context.Background()
	if _, err := b.PollCommands(ctx, 4); err != nil {
		t.Fatalf("poll after a refusal of the wait: %v", err)
	}
	if len(fc.calls) != 2 {
		t.Fatalf("calls = %d, want the held poll and its retry", len(fc.calls))
	}
	if got := fc.calls[0].body["waitMs"]; got != float64(workbridgev1.MaxWaitMS) {
		t.Fatalf("first poll waitMs = %v, want %d", got, workbridgev1.MaxWaitMS)
	}
	if _, held := fc.calls[1].body["waitMs"]; held {
		t.Fatal("the retry still asked for the wait")
	}
	if _, err := b.PollCommands(ctx, 4); err != nil {
		t.Fatalf("second poll: %v", err)
	}
	if _, held := fc.calls[2].body["waitMs"]; held {
		t.Fatal("the refusal was not latched: the next poll asked for the wait again")
	}
}

// TestPollCommandsReportsStallsAndDropsTheReportACoreRefuses is IMPL-119: the command poll carries the stalled works, and a Core
// that does not know the field gets the same poll without it, still held, and no report until the bridge is built again.
func TestPollCommandsReportsStallsAndDropsTheReportACoreRefuses(t *testing.T) {
	refuse := false
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, c call) {
		if _, reported := c.body["stalled"]; reported && refuse {
			machinehttp.WriteError(w, wire.NewError(wire.CodeInvalidRequest, "unknown field stalled"))
			return
		}
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.CommandsResponse{Header: wire.V1()})
	})
	b := newBridge(t, srv, noStates{})
	b.ReportPushStall(workstate.PushStall{WorkID: "work-1", Events: 2, FirstSeq: 5, Since: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC), Code: "internal"})
	poll := func(calls int) map[string]any {
		t.Helper()
		if _, err := b.PollCommands(context.Background(), 4); err != nil {
			t.Fatalf("poll: %v", err)
		}
		if len(fc.calls) != calls {
			t.Fatalf("calls = %d, want %d", len(fc.calls), calls)
		}
		return fc.calls[calls-1].body
	}
	if body := poll(1); body["stalled"] == nil {
		t.Fatalf("poll %v carries no report", body)
	}
	refuse = true
	for _, calls := range []int{3, 4} {
		body := poll(calls)
		if body["stalled"] != nil || body["waitMs"] != float64(workbridgev1.MaxWaitMS) {
			t.Fatalf("poll %v; want a held poll without the report", body)
		}
	}
}

// TestEveryStalledWorkIsReportedInItsTurn is IMPL-119: with more stalled works than one poll takes, the polls after it name the others, and a
// record the contract does not carry is left out alone and never silences the report.
func TestEveryStalledWorkIsReportedInItsTurn(t *testing.T) {
	b := &Bridge{}
	since := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	for i := range workbridgev1.MaxStalledWorks + 1 {
		b.ReportPushStall(workstate.PushStall{WorkID: fmt.Sprintf("work-%02d", i), Events: 1, FirstSeq: 1, Since: since, Code: "internal"})
	}
	b.ReportPushStall(workstate.PushStall{WorkID: "work-broken", Events: 1, FirstSeq: 1, Since: time.Date(9999, 12, 31, 23, 0, 0, 0, time.FixedZone("", -5*3600)), Code: "internal"})
	seen := map[string]bool{}
	for range 2 {
		stalled := b.reportedStalls()
		if len(stalled) != workbridgev1.MaxStalledWorks || !workbridgev1.ValidStalled(stalled) {
			t.Fatalf("a poll carries %d works, valid %v", len(stalled), workbridgev1.ValidStalled(stalled))
		}
		for _, s := range stalled {
			seen[s.WorkID] = true
		}
	}
	if len(seen) != workbridgev1.MaxStalledWorks+1 || seen["work-broken"] {
		t.Fatalf("two polls named %d works, the broken one %v", len(seen), seen["work-broken"])
	}
}

type deadlineProbe struct {
	deadline time.Time
	calls    int
}

// Sign captures the outgoing deadline and stops the request before dialing.
func (s *deadlineProbe) Sign(r *http.Request, _ string) error {
	s.deadline, _ = r.Context().Deadline()
	s.calls++
	return errors.New("stop at signing")
}

func TestHeldRequestsCapTheConfiguredDeadlineWithoutCappingPlainCalls(t *testing.T) {
	for _, cfg := range []struct {
		configured time.Duration
		want       time.Duration
	}{{35 * time.Second, 35 * time.Second}, {90 * time.Second, 55 * time.Second}} {
		t.Run(cfg.configured.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				probe := &deadlineProbe{}
				client := machinehttp.NewClient("http://127.0.0.1:18616", cfg.configured, probe)
				b, err := New(client, testHost, noStates{}, WithHeldTimeout(cfg.configured))
				if err != nil {
					t.Fatal(err)
				}
				start := time.Now()
				for _, send := range []func() error{
					func() error { _, err := b.PollCommands(t.Context(), 4); return err },
					func() error {
						_, err := b.WaitRuns(t.Context(), []workbridgev1.RunToken{{RunID: "r1"}}, workbridgev1.MaxWaitMS)
						return err
					},
				} {
					if err := send(); err == nil || !strings.Contains(err.Error(), "stop at signing") || probe.deadline.Sub(start) != cfg.want {
						t.Fatalf("positive wait: deadline=%v, error=%v, want %s", probe.deadline, err, cfg.want)
					}
				}
				if _, err := b.pollCommands(t.Context(), 4, 0, nil); err == nil || !probe.deadline.IsZero() || probe.calls != 3 {
					t.Fatalf("plain call: deadline=%v, calls=%d, error=%v", probe.deadline, probe.calls, err)
				}
			})
		})
	}
}

// TestWaitRunsReturnsChangedRunsAndAsksAgainAfterNotFound checks design D6: the runs wait sends the run tokens and the wait, returns the
// changed runs, and a 404 of Core is refused without a latch: the next call asks Core again, and the pacing belongs to the held loop.
func TestWaitRunsReturnsChangedRunsAndAsksAgainAfterNotFound(t *testing.T) {
	answers := 0
	srv, fc := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		answers++
		if answers == 1 {
			machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.RunsWaitResponse{Header: wire.V1(), Runs: []workbridgev1.RunToken{{RunID: "run-1", Token: "t2"}}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	b := newBridge(t, srv, noStates{})
	ctx := context.Background()
	changed, err := b.WaitRuns(ctx, []workbridgev1.RunToken{{RunID: "run-1", Token: "t1"}}, workbridgev1.MaxWaitMS)
	if err != nil {
		t.Fatalf("wait for runs: %v", err)
	}
	if len(changed) != 1 || changed[0].RunID != "run-1" || changed[0].Token != "t2" {
		t.Fatalf("changed = %+v, want run-1 with token t2", changed)
	}
	if !strings.Contains(fc.calls[0].path, "work:runs:wait") {
		t.Fatalf("path = %q, want the runs wait route", fc.calls[0].path)
	}
	if got := fc.calls[0].body["waitMs"]; got != float64(workbridgev1.MaxWaitMS) {
		t.Fatalf("waitMs = %v, want %d", got, workbridgev1.MaxWaitMS)
	}
	if _, err := b.WaitRuns(ctx, []workbridgev1.RunToken{{RunID: "run-1", Token: "t2"}}, workbridgev1.MaxWaitMS); !errors.Is(err, ErrWaitUnsupported) {
		t.Fatalf("404 answer: err = %v, want ErrWaitUnsupported", err)
	}
	if _, err := b.WaitRuns(ctx, []workbridgev1.RunToken{{RunID: "run-1", Token: "t2"}}, workbridgev1.MaxWaitMS); !errors.Is(err, ErrWaitUnsupported) || len(fc.calls) != 3 {
		t.Fatalf("after the 404 the wait was not asked again: err %v, calls %d", err, len(fc.calls))
	}
}

func TestHeldCommandsAndRunsKeepConfiguredBridgeTimeout(t *testing.T) {
	srv, _ := newFakeCore(t, func(w http.ResponseWriter, _ call) {
		time.Sleep(150 * time.Millisecond)
		machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.CommandsResponse{Header: wire.V1()})
	})
	client := machinehttp.NewClient(srv.URL, 30*time.Millisecond, headerSigner{})
	b, err := New(client, testHost, noStates{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.PollCommands(t.Context(), 4); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("commands ignored the configured timeout: %v", err)
	}
	if _, err := b.WaitRuns(t.Context(), []workbridgev1.RunToken{{RunID: "r1"}}, workbridgev1.MaxWaitMS); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("runs ignored the configured timeout: %v", err)
	}
}

// TestReportOfKeepsRunID checks that the run Core reports reaches the executor report (design D6).
func TestReportOfKeepsRunID(t *testing.T) {
	out, err := reportOf("exec-1", workbridgev1.Report{Header: wire.V1(), ExecutionRequestID: "exec-1", Status: workbridgev1.StatusRunning, RunID: "run-1"})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if out.RunID != "run-1" {
		t.Fatalf("RunID = %q, want run-1", out.RunID)
	}
}
