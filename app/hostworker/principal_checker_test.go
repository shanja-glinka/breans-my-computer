package hostworker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// scriptedReader answers a reading per principal and records every read with its maxAge.
type scriptedReader struct {
	mu       sync.Mutex
	readings map[string]Reading
	reads    []string
	maxAges  []time.Duration
	at       time.Time
}

func (r *scriptedReader) Read(_ context.Context, t CheckTarget, maxAge time.Duration) Reading {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads = append(r.reads, t.ID)
	r.maxAges = append(r.maxAges, maxAge)
	reading := r.readings[t.ID]
	if reading.ReadAt.IsZero() {
		r.at = r.at.Add(time.Second)
		reading.ReadAt = r.at
	}
	return reading
}

func (r *scriptedReader) set(id string, reading Reading) {
	r.mu.Lock()
	r.readings[id] = reading
	r.mu.Unlock()
}

func (r *scriptedReader) readsOf(id string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, read := range r.reads {
		if read == id {
			n++
		}
	}
	return n
}

// recordingSink keeps every batch it was given.
type recordingSink struct {
	mu      sync.Mutex
	batches [][]orch.PrincipalCheck
	err     error
	receipt orch.CheckReceipt
}

func (s *recordingSink) ReportChecks(_ context.Context, checks []orch.PrincipalCheck) (orch.CheckReceipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.batches = append(s.batches, append([]orch.PrincipalCheck(nil), checks...))
	if s.err != nil {
		return orch.CheckReceipt{}, s.err
	}
	return s.receipt, nil
}

func (s *recordingSink) all() []orch.PrincipalCheck {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []orch.PrincipalCheck
	for _, b := range s.batches {
		out = append(out, b...)
	}
	return out
}

func (s *recordingSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.batches)
}

func okReading(version string, windows ...orch.CheckWindow) Reading {
	return Reading{Outcome: ReadOK, Version: version, Windows: windows}
}

func newChecker(targets []CheckTarget, readings map[string]Reading) (*PrincipalChecker, *scriptedReader, *recordingSink) {
	reader := &scriptedReader{readings: readings, at: time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)}
	sink := &recordingSink{}
	return NewPrincipalChecker(targets, reader, sink, nil), reader, sink
}

// The schedule covers the principals the host registered, not a fixed pair, in batches of at most
// eight; a principal this host cannot read is left out of the report.
func TestCheckerReportsEveryRegisteredPrincipalInBatches(t *testing.T) {
	var targets []CheckTarget
	readings := map[string]Reading{}
	for i := range 10 {
		id := fmt.Sprintf("worker-p%02d", i)
		targets = append(targets, CheckTarget{ID: id, Provider: "claude"})
		readings[id] = okReading("v" + id)
	}
	targets = append(targets, CheckTarget{ID: "worker-unreadable", Provider: "claude"})
	readings["worker-unreadable"] = Reading{Outcome: ReadNotConfigured}
	checker, reader, sink := newChecker(targets, readings)
	checker.Round(context.Background(), checker.targets)
	if len(sink.batches) != 2 || len(sink.batches[0]) != orch.MaxCheckPrincipals || len(sink.batches[1]) != 2 {
		t.Fatalf("ten readable principals go in batches of eight: %d batches", len(sink.batches))
	}
	for _, c := range sink.all() {
		if c.Status != orch.CheckValid || c.CredentialVersion != "v"+c.PrincipalID || c.CheckedAt.IsZero() {
			t.Errorf("check: %+v", c)
		}
		if c.PrincipalID == "worker-unreadable" {
			t.Error("a principal without an instrument was reported")
		}
	}
	if len(reader.reads) != 11 {
		t.Fatalf("every target is read: %d", len(reader.reads))
	}
	for _, age := range reader.maxAges {
		if age >= quotaCheckTTL || age <= 0 {
			t.Errorf("a regular round must ask for a reading younger than the interval: %v", age)
		}
	}
}

// What the host reports for each finding (H4), including the rule that one refusal of the
// provider is shown but only two in a row make the login expired.
func TestCheckerMapsReadingsToStatuses(t *testing.T) {
	ctx := context.Background()
	target := CheckTarget{ID: "w-claude", Provider: "claude"}
	at := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	reading := func(r Reading, minutes int) Reading {
		r.ReadAt = at.Add(time.Duration(minutes) * time.Minute)
		return r
	}
	step := func(checker *PrincipalChecker, sink *recordingSink, reader *scriptedReader, r Reading) orch.PrincipalCheck {
		reader.set(target.ID, r)
		checker.Round(ctx, checker.targets)
		all := sink.all()
		return all[len(all)-1]
	}
	refused := func(version string, minutes int) Reading {
		return reading(Reading{Outcome: ReadAuthRefused, Code: CodeAuthRefused, Version: version}, minutes)
	}

	t.Run("two refusals in a row", func(t *testing.T) {
		checker, reader, sink := newChecker([]CheckTarget{target}, map[string]Reading{})
		first := step(checker, sink, reader, refused("v1", 0))
		second := step(checker, sink, reader, refused("v1", 5))
		third := step(checker, sink, reader, refused("v1", 10))
		if first.Status != orch.CheckError || first.Code != CodeAuthRefused || second.Status != orch.CheckExpired || third.Status != orch.CheckExpired {
			t.Fatalf("statuses: %q %q %q", first.Status, second.Status, third.Status)
		}
	})
	t.Run("an answer in between starts the count again", func(t *testing.T) {
		checker, reader, sink := newChecker([]CheckTarget{target}, map[string]Reading{})
		step(checker, sink, reader, refused("v1", 0))
		if ok := step(checker, sink, reader, reading(okReading("v1"), 5)); ok.Status != orch.CheckValid {
			t.Fatalf("answer: %+v", ok)
		}
		if again := step(checker, sink, reader, refused("v1", 10)); again.Status != orch.CheckError {
			t.Fatalf("one refusal after an answer: %+v", again)
		}
		step(checker, sink, reader, reading(Reading{Outcome: ReadError, Code: CodeProviderFailed, Version: "v1"}, 15))
		if again := step(checker, sink, reader, refused("v1", 20)); again.Status != orch.CheckError {
			t.Fatalf("a failure in between is not a refusal: %+v", again)
		}
	})
	t.Run("a new login starts the count again", func(t *testing.T) {
		checker, reader, sink := newChecker([]CheckTarget{target}, map[string]Reading{})
		step(checker, sink, reader, refused("v1", 0))
		if again := step(checker, sink, reader, refused("v2", 5)); again.Status != orch.CheckError || again.CredentialVersion != "v2" {
			t.Fatalf("a refusal of another login: %+v", again)
		}
	})
	t.Run("one reading is never counted twice", func(t *testing.T) {
		checker, reader, sink := newChecker([]CheckTarget{target}, map[string]Reading{})
		step(checker, sink, reader, refused("v1", 0))
		if again := step(checker, sink, reader, refused("v1", 0)); again.Status != orch.CheckError {
			t.Fatalf("the same cached reading twice: %+v", again)
		}
	})
	t.Run("activation drops the refusals of the old login", func(t *testing.T) {
		checker, reader, sink := newChecker([]CheckTarget{target}, map[string]Reading{})
		step(checker, sink, reader, refused("v1", 0))
		checker.Activated(target.ID, "")
		if again := step(checker, sink, reader, refused("v1", 5)); again.Status != orch.CheckError {
			t.Fatalf("after an activation: %+v", again)
		}
	})
	t.Run("a login that is gone, then refused by invalid_grant", func(t *testing.T) {
		checker, reader, sink := newChecker([]CheckTarget{target}, map[string]Reading{})
		step(checker, sink, reader, reading(okReading("v7"), 0))
		gone := step(checker, sink, reader, reading(Reading{Outcome: ReadNoLogin}, 5))
		if gone.Status != orch.CheckNoLogin || gone.CredentialVersion != "v7" {
			t.Fatalf("no login is reported under the version the Orchestrator knows: %+v", gone)
		}
		checker.InvalidGrant(target.ID, "")
		expired := step(checker, sink, reader, reading(Reading{Outcome: ReadNoLogin}, 10))
		if expired.Status != orch.CheckExpired || expired.Code != CodeInvalidGrant || expired.CredentialVersion != "v7" {
			t.Fatalf("invalid_grant: %+v", expired)
		}
		step(checker, sink, reader, reading(okReading("v8"), 15))
		if after := step(checker, sink, reader, reading(Reading{Outcome: ReadNoLogin, Version: "v8"}, 20)); after.Status != orch.CheckNoLogin {
			t.Fatalf("the refusal belongs to the login that is gone: %+v", after)
		}
	})
	t.Run("invalid_grant of a login activated after the last check", func(t *testing.T) {
		checker, reader, sink := newChecker([]CheckTarget{target}, map[string]Reading{})
		step(checker, sink, reader, reading(okReading("v1"), 0))
		// v2 is activated (and registered); before its first check the refresh of v2 is refused and
		// the store clears its record, so the reading finds no version at all.
		checker.Activated(target.ID, "v2")
		checker.InvalidGrant(target.ID, "v2")
		expired := step(checker, sink, reader, reading(Reading{Outcome: ReadNoLogin}, 5))
		if expired.Status != orch.CheckExpired || expired.Code != CodeInvalidGrant || expired.CredentialVersion != "v2" {
			t.Fatalf("the login that was refused is v2, not the v1 checked before: %+v", expired)
		}
	})
	t.Run("the refusal names a version the checker had not seen", func(t *testing.T) {
		checker, reader, sink := newChecker([]CheckTarget{target}, map[string]Reading{})
		step(checker, sink, reader, reading(okReading("v1"), 0))
		checker.InvalidGrant(target.ID, "v3")
		expired := step(checker, sink, reader, reading(Reading{Outcome: ReadNoLogin}, 5))
		if expired.Status != orch.CheckExpired || expired.CredentialVersion != "v3" {
			t.Fatalf("the version of the refusal wins over the last seen: %+v", expired)
		}
	})
	t.Run("a refusal recorded before the activation was reported is kept for that login only", func(t *testing.T) {
		checker, reader, sink := newChecker([]CheckTarget{target}, map[string]Reading{})
		step(checker, sink, reader, reading(okReading("v1"), 0))
		checker.InvalidGrant(target.ID, "v2")
		checker.Activated(target.ID, "v2")
		if kept := step(checker, sink, reader, reading(Reading{Outcome: ReadNoLogin}, 5)); kept.Status != orch.CheckExpired || kept.CredentialVersion != "v2" {
			t.Fatalf("the refusal of v2 was lost by v2's own activation: %+v", kept)
		}
		checker.Activated(target.ID, "v3")
		if other := step(checker, sink, reader, reading(Reading{Outcome: ReadNoLogin}, 10)); other.Status != orch.CheckNoLogin || other.CredentialVersion != "v3" {
			t.Fatalf("v3 has not been refused: %+v", other)
		}
	})
	t.Run("other findings", func(t *testing.T) {
		checker, reader, sink := newChecker([]CheckTarget{target}, map[string]Reading{})
		failed := step(checker, sink, reader, reading(Reading{Outcome: ReadError, Code: CodeFolderFailed, Version: "v1"}, 0))
		if failed.Status != orch.CheckError || failed.Code != CodeFolderFailed || failed.CredentialVersion != "v1" {
			t.Fatalf("failure: %+v", failed)
		}
		bare := step(checker, sink, reader, reading(Reading{Outcome: ReadError, Version: "v1"}, 5))
		if bare.Code != CodeProviderFailed {
			t.Fatalf("a failure always carries a code: %+v", bare)
		}
	})
}

// The host never decides exhaustion (H3): windows used up are reported raw, as a valid check.
func TestCheckerReportsRawWindowsAndNeverExhausted(t *testing.T) {
	reset := time.Date(2026, 10, 13, 15, 0, 0, 0, time.UTC)
	var windows []orch.CheckWindow
	for i := range 6 {
		windows = append(windows, orch.CheckWindow{ID: fmt.Sprintf("seven_day_model%d", i), UsedPercent: 100, ResetsAt: &reset})
	}
	windows = append(windows, orch.CheckWindow{ID: "five_hour", UsedPercent: 100, ResetsAt: &reset}, orch.CheckWindow{ID: "seven_day", UsedPercent: 100, ResetsAt: &reset},
		orch.CheckWindow{ID: "extra", UsedPercent: 1}, orch.CheckWindow{ID: "extra2", UsedPercent: 1})
	target := CheckTarget{ID: "w-claude", Provider: "claude"}
	checker, _, sink := newChecker([]CheckTarget{target}, map[string]Reading{target.ID: okReading("v1", windows...)})
	checker.Round(context.Background(), checker.targets)
	got := sink.all()[0]
	if got.Status != orch.CheckValid || len(got.Windows) != orch.MaxCheckWindows || !got.WindowsTruncated {
		t.Fatalf("ten windows are cut to eight and flagged: %+v", got)
	}
	if got.Windows[0].ID != "five_hour" || got.Windows[1].ID != "seven_day" {
		t.Fatalf("the windows the exhaustion rule reads come first: %+v", got.Windows)
	}
	codex := CheckTarget{ID: "w-codex", Provider: "codex"}
	cw := []orch.CheckWindow{{ID: "codex_other/primary", UsedPercent: 5}, {ID: "codex/secondary", UsedPercent: 99}, {ID: "codex/primary", UsedPercent: 1}}
	got2, truncated := prioritizeWindows(codex.Provider, cw)
	if truncated || got2[0].ID != "codex/secondary" || got2[1].ID != "codex/primary" || got2[2].ID != "codex_other/primary" {
		t.Fatalf("codex main bucket first: %+v", got2)
	}
}

// A failed delivery is logged with the event and the reason, the round goes on with the next
// batch, and what the Orchestrator skipped is logged per principal.
func TestCheckerLogsADeliveryThatFailedAndWhatWasSkipped(t *testing.T) {
	var targets []CheckTarget
	readings := map[string]Reading{}
	for i := range 9 {
		id := fmt.Sprintf("p%d", i)
		targets = append(targets, CheckTarget{ID: id, Provider: "claude"})
		readings[id] = okReading("v1")
	}
	var logged bytes.Buffer
	checker, _, sink := newChecker(targets, readings)
	checker.log = slog.New(slog.NewTextHandler(&logged, nil))
	sink.err = errors.New("synthetic")
	checker.Round(context.Background(), checker.targets)
	if sink.count() != 2 {
		t.Fatalf("a failed batch must not stop the next: %d", sink.count())
	}
	if !strings.Contains(logged.String(), "event=principal_check_not_sent") || !strings.Contains(logged.String(), "reason=send_failed") || strings.Contains(logged.String(), "synthetic") {
		t.Fatalf("log: %s", logged.String())
	}
	logged.Reset()
	sink.err, sink.receipt = nil, orch.CheckReceipt{Skipped: []orch.CheckSkip{{PrincipalID: "p3", Reason: orch.CheckSkipFutureClock}}}
	checker.Round(context.Background(), targets[:1])
	if !strings.Contains(logged.String(), "principal=p3") || !strings.Contains(logged.String(), "reason=clock_ahead") {
		t.Fatalf("skip log: %s", logged.String())
	}
}

// A skip the Orchestrator reports is a WARN, except a repeat of a stored or older check
// (superseded), which is DEBUG (logging.md); the event is the same.
func TestCheckerLogsASupersededSkipAtDebugAndTheOthersAtWarn(t *testing.T) {
	tests := []struct {
		reason, level string
	}{
		{orch.CheckSkipUnknownPrincipal, "WARN"},
		{orch.CheckSkipFutureClock, "WARN"},
		{orch.CheckSkipTooOld, "WARN"},
		{orch.CheckSkipInvalid, "WARN"},
		{orch.CheckSkipSuperseded, "DEBUG"},
	}
	for _, tc := range tests {
		t.Run(tc.reason, func(t *testing.T) {
			t.Parallel()
			target := CheckTarget{ID: "p1", Provider: "claude"}
			var logged bytes.Buffer
			checker, _, sink := newChecker([]CheckTarget{target}, map[string]Reading{"p1": okReading("v1")})
			checker.log = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
			sink.receipt = orch.CheckReceipt{Skipped: []orch.CheckSkip{{PrincipalID: "p1", Reason: tc.reason}}}
			checker.Round(context.Background(), checker.targets)
			if !strings.Contains(logged.String(), "level="+tc.level+" ") || !strings.Contains(logged.String(), "event=principal_check_not_sent") || !strings.Contains(logged.String(), "reason="+tc.reason) {
				t.Fatalf("want %s: %s", tc.level, logged.String())
			}
		})
	}
}

// The targets are the registered principals of the two providers this host reads, however many
// there are; the fake stand's principal is not one.
func TestCheckTargetsOfAreTheRegisteredProviderPrincipals(t *testing.T) {
	targets := CheckTargetsOf([]ports.PrincipalInfo{
		{ID: "w-codex", Provider: "codex"}, {ID: "w-claude", Provider: "claude"}, {ID: "w-claude-2", Provider: "claude"}, {ID: "w-fake", Provider: "fake"},
	})
	if len(targets) != 3 || targets[0].ID != "w-codex" || targets[2].ID != "w-claude-2" || targets[2].Provider != "claude" {
		t.Fatalf("targets: %+v", targets)
	}
}

// An activation asks for the principal's read at once, but not within a minute of its last read;
// it reads that principal only, and a principal that is no target is ignored.
func TestCheckerActivationIsRateLimitedPerPrincipal(t *testing.T) {
	a, b := CheckTarget{ID: "a", Provider: "claude"}, CheckTarget{ID: "b", Provider: "claude"}
	checker, _, _ := newChecker([]CheckTarget{a, b}, map[string]Reading{"a": okReading("v1"), "b": okReading("v1")})
	now := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	checker.now = func() time.Time { return now }
	checker.Round(context.Background(), []CheckTarget{a})

	checker.Activated("a", "")
	checker.Activated("b", "")
	checker.Activated("not-mine", "")
	if len(checker.pending) != 2 {
		t.Fatalf("only targets are asked for: %v", checker.pending)
	}
	if got := checker.takeDue(now); len(got) != 1 || got[0].ID != "b" {
		t.Fatalf("b was never read and is due at once, a was read just now: %v", got)
	}
	if got := checker.takeDue(now.Add(CheckActivationGap - time.Second)); len(got) != 0 {
		t.Fatalf("a is not due inside the gap: %v", got)
	}
	if got := checker.takeDue(now.Add(CheckActivationGap)); len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("a is due when the gap has passed: %v", got)
	}
	checker.Activated("a", "")
	checker.Activated("a", "")
	if len(checker.pending) != 1 || !checker.pending["a"].Equal(now.Add(CheckActivationGap)) {
		t.Fatalf("repeated activations are one request: %v", checker.pending)
	}
}

// readerFunc is a CheckReader whose reads are scripted by a function.
type readerFunc func(ctx context.Context, t CheckTarget, maxAge time.Duration) Reading

func (f readerFunc) Read(ctx context.Context, t CheckTarget, maxAge time.Duration) Reading {
	return f(ctx, t, maxAge)
}

// An activation that arrives while a read of the principal runs was not served by that read (which
// may have read the old login): the request stays, and it is served once the gap after that read
// has passed, not at the next round five minutes later. An activation before the read starts is
// served by it.
func TestCheckerKeepsAnActivationThatArrivedDuringARead(t *testing.T) {
	a := CheckTarget{ID: "a", Provider: "claude"}
	now := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	var checker *PrincipalChecker
	reads := 0
	duringRead := true
	reader := readerFunc(func(context.Context, CheckTarget, time.Duration) Reading {
		reads++
		if duringRead {
			checker.Activated("a", "v2")
		}
		return Reading{Outcome: ReadError, Code: CodeLoginChanged, Version: "v1", ReadAt: now}
	})
	sink := &recordingSink{}
	checker = NewPrincipalChecker([]CheckTarget{a}, reader, sink, nil)
	checker.now = func() time.Time { return now }

	checker.Round(context.Background(), checker.targets)
	due, ok := checker.nextDue()
	if !ok || due.Before(now) || due.After(now.Add(checker.gap)) {
		t.Fatalf("the activation of the read's own time is lost or too late: %v %v (gap %v)", due, ok, checker.gap)
	}
	if got := checker.takeDue(now); len(got) != 0 {
		t.Fatalf("served inside the gap: %v", got)
	}
	got := checker.takeDue(now.Add(checker.gap))
	if len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("the kept request is not served after the gap: %v", got)
	}

	// A request made before the read starts is served by that read.
	duringRead = false
	checker.Activated("a", "v2")
	checker.Round(context.Background(), checker.targets)
	if _, ok := checker.nextDue(); ok {
		t.Fatal("a request the read served was kept")
	}
	if reads != 2 {
		t.Fatalf("reads: %d", reads)
	}
}

// A read that began under v1 and ended after v2 was activated and refused by the provider says
// nothing about v2: its result is dropped, it does not rewrite the version known of the principal
// or erase v2's refusal, and the next report is expired under v2 (the version the Orchestrator can
// match), served promptly.
func TestCheckerDropsALateReadOfAnOlderLoginAndKeepsTheRefusalOfTheNewer(t *testing.T) {
	a := CheckTarget{ID: "a", Provider: "claude"}
	now := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	var checker *PrincipalChecker
	late := true
	reader := readerFunc(func(context.Context, CheckTarget, time.Duration) Reading {
		if late {
			// The usage read of v1 is in flight when v2 is activated, and its refresh is refused:
			// the store clears the local version.
			checker.Activated("a", "v2")
			checker.InvalidGrant("a", "v2")
			return Reading{Outcome: ReadError, Code: CodeLoginChanged, Version: "v1", ReadAt: now}
		}
		return Reading{Outcome: ReadNoLogin, ReadAt: now.Add(time.Minute)}
	})
	sink := &recordingSink{}
	checker = NewPrincipalChecker([]CheckTarget{a}, reader, sink, nil)
	checker.now = func() time.Time { return now }

	checker.Round(context.Background(), checker.targets)
	if got := sink.all(); len(got) != 0 {
		t.Fatalf("the late read of v1 was reported: %+v", got)
	}
	if got := checker.takeDue(now.Add(checker.gap)); len(got) != 1 {
		t.Fatalf("the request that came meanwhile is not served: %v", got)
	}

	late = false
	checker.Round(context.Background(), checker.targets)
	got := sink.all()
	if len(got) != 1 || got[0].Status != orch.CheckExpired || got[0].Code != CodeInvalidGrant || got[0].CredentialVersion != "v2" {
		t.Fatalf("the next report must be expired under v2: %+v", got)
	}
}

// The read that a refusal (or an activation) asks for does not reuse a cached reading. The real
// Quota caches "no login" with its read time T; reusing it would send expired/v2 with the same
// checkedAt T, which the Orchestrator answers with superseded (it needs a strictly newer one).
func TestCheckerReadAskedByARefusalBypassesTheQuotaCache(t *testing.T) {
	quota, _, _, _ := newCheckFixture(t, map[string]string{"viena-codex": "v1", "viena-claude": ""})
	now := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)
	quota.now = func() time.Time { return now }
	target := CheckTarget{ID: "viena-claude", Provider: "claude"}
	sink := &recordingSink{}
	checker := NewPrincipalChecker([]CheckTarget{target}, quota, sink, nil)
	checker.now = func() time.Time { return now }

	checker.Round(context.Background(), checker.targets)
	first := sink.all()
	if len(first) != 1 || first[0].Status != orch.CheckNoLogin {
		t.Fatalf("first report: %+v", first)
	}

	// v2 was activated and refused before the checker heard of it; a minute on, the read it asked
	// for runs although the cached no-login is younger than the schedule's maxAge.
	checker.InvalidGrant(target.ID, "v2")
	now = now.Add(time.Minute)
	checker.Round(context.Background(), checker.targets)
	all := sink.all()
	if len(all) != 2 {
		t.Fatalf("reports: %+v", all)
	}
	second := all[1]
	if second.Status != orch.CheckExpired || second.Code != CodeInvalidGrant || second.CredentialVersion != "v2" || !second.CheckedAt.After(first[0].CheckedAt) {
		t.Fatalf("expired/v2 must carry a newer checkedAt than %v: %+v", first[0].CheckedAt, second)
	}

	// The next ordinary round uses the cache again.
	now = now.Add(time.Minute)
	checker.Round(context.Background(), checker.targets)
	if third := sink.all()[2]; !third.CheckedAt.Equal(second.CheckedAt) {
		t.Fatalf("the forced read was asked for once: %v vs %v", third.CheckedAt, second.CheckedAt)
	}
}

// Activated never blocks, even with nobody running the schedule.
func TestCheckerActivatedNeverBlocks(t *testing.T) {
	a := CheckTarget{ID: "a", Provider: "claude"}
	checker, _, _ := newChecker([]CheckTarget{a}, map[string]Reading{"a": okReading("v1")})
	done := make(chan struct{})
	go func() {
		for range 100 {
			checker.Activated("a", "")
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Activated blocked")
	}
}

// Run reports all principals on a first round and then every interval, and an activation in
// between reads only its principal, no sooner than the gap after that principal's last read.
func TestCheckerRunSchedulesRoundsAndActivationReads(t *testing.T) {
	a, b := CheckTarget{ID: "a", Provider: "claude"}, CheckTarget{ID: "b", Provider: "codex"}
	checker, reader, sink := newChecker([]CheckTarget{a, b}, map[string]Reading{"a": okReading("v1"), "b": okReading("v1")})
	checker.first, checker.interval, checker.gap = time.Millisecond, 400*time.Millisecond, 120*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		checker.Run(ctx)
		close(done)
	}()
	defer func() {
		cancel()
		<-done
	}()
	waitUntil(t, func() bool { return reader.readsOf("a") == 1 && reader.readsOf("b") == 1 }, "the first round")
	started := time.Now()
	checker.Activated("a", "")
	waitUntil(t, func() bool { return reader.readsOf("a") == 2 }, "the activation read")
	if since := time.Since(started); since < 60*time.Millisecond {
		t.Fatalf("an activation read inside the gap of the last read: %v", since)
	}
	if reader.readsOf("b") != 1 {
		t.Fatalf("an activation reads its principal only: %d", reader.readsOf("b"))
	}
	waitUntil(t, func() bool { return reader.readsOf("a") >= 3 && reader.readsOf("b") >= 2 }, "the next regular round")
	if sink.count() < 3 {
		t.Fatalf("batches: %d", sink.count())
	}
}

func waitUntil(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
