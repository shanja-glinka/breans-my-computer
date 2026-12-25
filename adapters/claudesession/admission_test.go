package claudesession

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestTurnReservationSerializesOpeningAndSteer(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	enter, release := make(chan struct{}), make(chan struct{})
	h.runner.beforeWrite = func(f *fakeSession, line string) {
		if strings.Contains(line, `"uuid":"u1"`) {
			close(enter)
			select {
			case <-release:
			case <-f.done:
			}
		}
	}
	id := h.startThread()
	started, steered := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := h.srv.StartTurn(t.Context(), id, ports.TurnInput{ClientMessageID: "u1", Text: "one"})
		started <- err
	}()
	waitValue(t, enter)
	go func() {
		_, err := h.srv.SteerTurn(t.Context(), id, "u1", ports.TurnInput{ClientMessageID: "u2", Text: "two"})
		steered <- err
	}()
	close(release)
	if err := waitValue(t, started); err != nil {
		t.Fatal(err)
	}
	if err := waitValue(t, steered); err != nil {
		t.Fatal(err)
	}
	lines := h.runner.session(t, 0).written()
	if len(lines) != 2 || !strings.Contains(lines[0], `"uuid":"u1"`) || !strings.Contains(lines[1], `"uuid":"u2"`) {
		t.Fatalf("stdin order: %v", lines)
	}
}

func TestSteerRechecksTurnAtSendBoundary(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id := h.startThread()
	h.startTurn(id, "u1", "one")
	f := h.runner.session(t, 0)
	h.ackOpening(f, "u1")
	th := h.srv.find(id)
	th.mu.Lock()
	serial := th.turnSerial
	th.mu.Unlock()
	in := ports.TurnInput{ClientMessageID: "late", Text: "late"}
	line, err := encodeInput(in)
	if err != nil {
		t.Fatal(err)
	}
	f.send(resultLine("success", false, 1, 0, 0, 1))
	untilCompleted(t, h.srv.Events())
	h.startTurn(id, "u2", "two")
	if _, err := th.sendInput(t.Context(), "u1", serial, in, line); !errors.Is(err, ports.ErrNoActiveTurn) {
		t.Fatalf("stale send admission: %v", err)
	}
	if n := len(f.written()); n != 2 {
		t.Fatalf("stale steer was written: %d lines", n)
	}
}

func TestInterruptRechecksTargetAtSendBoundary(t *testing.T) {
	waiting, release := make(chan struct{}), make(chan struct{})
	first := true
	ids := testIDs(func() (string, error) {
		if first {
			first = false
			return "test-thread", nil
		}
		close(waiting)
		select {
		case <-release:
			return "test-interrupt", nil
		case <-t.Context().Done():
			return "", t.Context().Err()
		}
	})
	h := newHarnessWithConfig(t, Config{IDs: ids})
	id := h.startThread()
	h.startTurn(id, "u1", "one")
	f := h.runner.session(t, 0)
	h.ackOpening(f, "u1")
	done := make(chan error, 1)
	go func() { done <- h.srv.InterruptTurn(t.Context(), id, "u1") }()
	waitValue(t, waiting)
	f.send(resultLine("success", false, 1, 0, 0, 1))
	untilCompleted(t, h.srv.Events())
	h.startTurn(id, "u2", "two")
	close(release)
	if err := waitValue(t, done); err != nil {
		t.Fatal(err)
	}
	if n := len(f.written()); n != 2 {
		t.Fatalf("interrupt for the ended turn was written: %d lines", n)
	}
}

func TestDuplicateClientMessageIDIsNeverRewritten(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id := h.startThread()
	h.startTurn(id, "u1", "one")
	f := h.runner.session(t, 0)
	for _, acked := range []bool{false, true} {
		if acked {
			h.ackOpening(f, "u1")
		}
		in := ports.TurnInput{ClientMessageID: "u1", Text: "duplicate"}
		if _, err := h.srv.StartTurn(t.Context(), id, in); !errors.Is(err, errDuplicateInput) {
			t.Fatalf("duplicate start after ack=%v: %v", acked, err)
		}
		if _, err := h.srv.SteerTurn(t.Context(), id, "u1", in); !errors.Is(err, errDuplicateInput) {
			t.Fatalf("duplicate steer after ack=%v: %v", acked, err)
		}
	}
	f.send(resultLine("success", false, 1, 0, 0, 1))
	untilCompleted(t, h.srv.Events())
	if _, err := h.srv.StartTurn(t.Context(), id, ports.TurnInput{ClientMessageID: "u1", Text: "duplicate"}); !errors.Is(err, errDuplicateInput) {
		t.Fatalf("duplicate after result: %v", err)
	}
	if n := len(f.written()); n != 1 {
		t.Fatalf("duplicate input was written: %d lines", n)
	}
}

func TestTurnOverridesMustMatchThread(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id, err := h.srv.StartThread(t.Context(), ports.ThreadSpec{Cwd: h.cwd, Model: "sonnet", Effort: "high"})
	if err != nil {
		t.Fatal(err)
	}
	f := h.runner.session(t, 0)
	for _, tt := range []struct {
		model, effort string
		want          string
	}{
		{model: "haiku", want: "claude turn model differs from thread model"},
		{effort: "low", want: "claude turn effort differs from thread effort"},
	} {
		input := ports.TurnInput{
			ClientMessageID: "unsupported", Model: tt.model, Effort: tt.effort,
			Images: []string{filepath.Join(h.cwd, "missing.png")},
		}
		if _, err := h.srv.StartTurn(t.Context(), id, input); err == nil || err.Error() != tt.want {
			t.Fatalf("invalid StartTurn override: %v, want %q", err, tt.want)
		}
	}
	equal := ports.TurnInput{ClientMessageID: "u1", Text: "one", Model: "sonnet", Effort: "high"}
	if _, err := h.srv.StartTurn(t.Context(), id, equal); err != nil {
		t.Fatal(err)
	}
	for _, in := range []ports.TurnInput{
		{ClientMessageID: "unsupported-model", Text: "two", Model: "haiku"},
		{ClientMessageID: "unsupported-effort", Text: "two", Effort: "low"},
	} {
		if _, err := h.srv.SteerTurn(t.Context(), id, "u1", in); err == nil {
			t.Fatalf("SteerTurn accepted a different setting: %+v", in)
		}
	}
	if _, err := h.srv.SteerTurn(t.Context(), id, "u1", ports.TurnInput{ClientMessageID: "u2", Text: "two"}); err != nil {
		t.Fatal(err)
	}
	if n := len(f.written()); n != 2 {
		t.Fatalf("unsupported overrides reached stdin: %d lines", n)
	}
}

type testIDs func() (string, error)

// NewID returns the next test ID or the injected error.
func (gen testIDs) NewID() (string, error) { return gen() }

type fixedClock struct{ at time.Time }

// Now returns the fixed time of the test clock.
func (c fixedClock) Now() time.Time { return c.at }

func TestInjectedIDsAndClock(t *testing.T) {
	entropy := errors.New("test entropy failure")
	n := 0
	ids := testIDs(func() (string, error) {
		n++
		switch n {
		case 2:
			return "test-thread", nil
		case 4:
			return "test-control", nil
		default:
			return "", entropy
		}
	})
	at := time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC)
	h := newHarnessWithConfig(t, Config{IDs: ids, Clock: fixedClock{at}})
	spec := ports.ThreadSpec{Cwd: h.cwd}
	if _, err := h.srv.StartThread(t.Context(), spec); !errors.Is(err, entropy) || h.runner.count() != 0 {
		t.Fatalf("thread ID failure: %v, starts=%d", err, h.runner.count())
	}
	id := h.startThread()
	if id != "test-thread" {
		t.Fatalf("thread ID %q", id)
	}
	h.startTurn(id, "u1", "hi")
	f := h.runner.session(t, 0)
	f.send(lifecycle("u1", "started"))
	ev := nextEventKind(t, h.srv.Events(), ports.AgentTurnStarted)
	if !ev.At.Equal(at) {
		t.Fatalf("event timestamp %s, want %s", ev.At, at)
	}
	if err := h.srv.InterruptTurn(t.Context(), id, "u1"); !errors.Is(err, entropy) || len(f.written()) != 1 {
		t.Fatalf("interrupt ID failure: %v, writes=%d", err, len(f.written()))
	}
	if err := h.srv.InterruptTurn(t.Context(), id, "u1"); err != nil {
		t.Fatal(err)
	}
	if line := f.written()[1]; !strings.Contains(line, `"request_id":"test-control"`) {
		t.Fatalf("unexpected control request: %s", line)
	}
}

func TestResultFailureDiagnosticsAreConstant(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id := h.startThread()
	f := h.runner.session(t, 0)
	for _, tt := range []struct{ id, subtype, want string }{
		{"u1", "error_during_execution", "claude execution failed"},
		{"u2", "error_max_turns", "claude turn limit reached"},
		{"u3", "error_max_budget_usd", "claude budget limit reached"},
		{"u4", "error_max_structured_output_retries", "claude structured output retry limit reached"},
		{"u5", "user input secret", "claude result failed"},
		{"u6", "", "claude result failed"},
	} {
		h.startTurn(id, tt.id, "hi")
		h.ackOpening(f, tt.id)
		f.send(resultLine(tt.subtype, true, 1, 0, 0, 1))
		evs := untilCompleted(t, h.srv.Events())
		if ev := evs[len(evs)-1]; ev.Status != "failed" || ev.Error != tt.want {
			t.Fatalf("result %s: got status=%q error=%q want %q", tt.id, ev.Status, ev.Error, tt.want)
		}
	}
}

// TestRefusalOfTheProviderIsTypedAndNotSaid: the limit and the lost login reach the host as kinds, and the CLI's own words about
// them are no message of the agent.
func TestRefusalOfTheProviderIsTypedAndNotSaid(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id := h.startThread()
	f := h.runner.session(t, 0)
	refused := func(word string) map[string]any {
		line := assistantText("You've hit your 5-hour limit")
		line["error"] = word
		return line
	}
	limit := func(status string) map[string]any {
		return map[string]any{"type": "rate_limit_event", "rate_limit_info": map[string]any{"status": status, "resetsAt": 1797940800}}
	}
	reset := time.Unix(1797940800, 0).UTC()
	for _, tt := range []struct {
		id    string
		lines []map[string]any
		kind  ports.ErrorKind
		until time.Time
	}{
		{"u1", []map[string]any{limit("rejected"), refused("rate_limit")}, ports.ErrorKindRateLimit, reset},
		{"u2", []map[string]any{refused("rate_limit")}, ports.ErrorKindRateLimit, time.Time{}},
		{"u3", []map[string]any{refused("authentication_failed")}, ports.ErrorKindAuthLost, time.Time{}},
		{"u4", []map[string]any{limit("rejected"), limit("allowed")}, "", time.Time{}},
	} {
		h.startTurn(id, tt.id, "hi")
		h.ackOpening(f, tt.id)
		for _, line := range tt.lines {
			f.send(line)
		}
		f.send(resultLine("success", true, 0, 0, 0, 0))
		evs := untilCompleted(t, h.srv.Events())
		if ev := evs[len(evs)-1]; ev.Status != "failed" || ev.ErrorKind != tt.kind || !ev.LimitUntil.Equal(tt.until) {
			t.Fatalf("%s: %+v", tt.id, ev)
		}
		for _, ev := range evs {
			if ev.Kind == ports.AgentMessageCompleted {
				t.Fatalf("%s: the refusal became a message %q", tt.id, ev.Text)
			}
		}
	}
}

// TestARefusedInputIsNotPassedByTheAnswerToTheNext: the provider refused the first input while the second waited; the answer to the
// second does not make the turn a success.
func TestARefusedInputIsNotPassedByTheAnswerToTheNext(t *testing.T) {
	h := newHarness(t, 20*time.Millisecond)
	id := h.startThread()
	f := h.runner.session(t, 0)
	h.startTurn(id, "u1", "first")
	h.ackOpening(f, "u1")
	if _, err := h.srv.SteerTurn(t.Context(), id, "u1", ports.TurnInput{ClientMessageID: "u2", Text: "second"}); err != nil {
		t.Fatal(err)
	}
	f.send(map[string]any{"type": "rate_limit_event", "rate_limit_info": map[string]any{"status": "rejected", "resetsAt": "soon"}})
	f.send(resultLine("success", true, 0, 0, 0, 0))
	f.send(lifecycle("u2", "started"))
	f.send(assistantText("answer to the second"))
	f.send(resultLine("success", false, 1, 0, 0, 1))
	evs := untilCompleted(t, h.srv.Events())
	if ev := evs[len(evs)-1]; ev.Status != "failed" || ev.ErrorKind != ports.ErrorKindRateLimit || !ev.LimitUntil.IsZero() {
		t.Fatalf("%+v", ev)
	}
}

type spawnTestContextKey struct{}

func TestBeforeSpawnChecksStartResumeAndRespawn(t *testing.T) {
	cause := errors.New("private preflight diagnostic")
	var refuse bool
	var sequence []string
	ctx := context.WithValue(t.Context(), spawnTestContextKey{}, "request")
	h := newHarnessWithConfig(t, Config{ResumeWindow: 20 * time.Millisecond, BeforeSpawn: func(ctx context.Context) error {
		if ctx.Value(spawnTestContextKey{}) != "request" {
			t.Error("spawn preflight lost the caller's context")
		}
		sequence = append(sequence, "check")
		if refuse {
			return cause
		}
		return nil
	}})
	h.runner.onStart = func(*fakeSession, ports.Process) {
		sequence = append(sequence, "spawn")
	}
	verifyRefusal := func(err error, starts int) {
		t.Helper()
		if !errors.Is(err, ports.ErrNotStarted) || !errors.Is(err, cause) || err.Error() != "claude process start refused by preflight" ||
			h.runner.count() != starts {
			t.Fatalf("preflight refusal: %v, starts=%d (want %d)", err, h.runner.count(), starts)
		}
	}
	spec := ports.ThreadSpec{Cwd: h.cwd}
	refuse = true
	_, err := h.srv.StartThread(ctx, spec)
	verifyRefusal(err, 0)
	refuse = false
	id, err := h.srv.StartThread(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	h.writeReadyJournal(id, "")

	const resumed = "kept-thread"
	h.writeReadyJournal(resumed, "")
	refuse = true
	verifyRefusal(h.srv.ResumeThread(ctx, resumed, spec), 1)
	refuse = false
	if err := h.srv.ResumeThread(ctx, resumed, spec); err != nil {
		t.Fatal(err)
	}

	in := ports.TurnInput{ClientMessageID: "u1", Text: "hi"}
	if _, err := h.srv.StartTurn(ctx, id, in); err != nil {
		t.Fatal(err)
	}
	f := h.runner.session(t, 0)
	h.ackOpening(f, "u1")
	f.die()
	untilCompleted(t, h.srv.Events())
	in.ClientMessageID = "u2"
	refuse = true
	_, err = h.srv.StartTurn(ctx, id, in)
	verifyRefusal(err, 2)
	refuse = false
	if _, err := h.srv.StartTurn(ctx, id, in); err != nil {
		t.Fatal(err)
	}
	want := []string{"check", "check", "spawn", "check", "check", "spawn", "check", "check", "spawn"}
	if !slices.Equal(sequence, want) {
		t.Fatalf("preflight and spawn order = %v, want %v", sequence, want)
	}
}
