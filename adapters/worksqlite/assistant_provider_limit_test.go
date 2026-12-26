package worksqlite_test

import (
	"errors"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// providerLimitTerminal is the running state of the attempt, ended by the provider CLI at the limit of its login with the reset
// until (RFC 3339, empty for a terminal that is no limit).
func providerLimitTerminal(running workleasev1.LocalState, req workleasev1.StartRequest, until string) workleasev1.LocalState {
	state := running
	state.Version++
	state.Stage = workleasev1.Terminal
	state.Terminal = &workleasev1.LocalTerminalV1{
		Header: wire.V1(), ExecutionRequestID: req.ExecutionRequestID, NativeTurnID: "native-turn", ReportRevision: 1,
		EndState: workleasev1.Failed, ObservedUsage: &workleasev1.Usage{}, ProviderLimitUntil: until,
	}
	return state
}

// attemptOf returns the attempt of the work with the execution ID, and the number of attempts the item of the work has spent.
func attemptOf(t *testing.T, st work.State, executionID string) work.Attempt {
	t.Helper()
	for _, a := range st.Attempts {
		if a.ExecutionRequestID == executionID {
			return a
		}
	}
	t.Fatalf("no attempt %q in the work", executionID)
	return work.Attempt{}
}

// A terminal that carries the provider limit holds the whole work until the reset, as the core does for a turn of the Work (IMPL-084 D-192, OQ-34). A
// turn whose process ended and that could write nowhere spends one attempt, and its task goes on by itself after the hold (D-245).
func TestProviderLimitTerminalHoldsTheWorkAndGoesOnByItself(t *testing.T) {
	f := openAssistantFixture(t)
	input := f.accept(t, 1)
	req := f.reserve(t, input)
	running := f.observeRunning(t, req)
	before, err := f.store.Load(t.Context(), workID)
	if err != nil {
		t.Fatal(err)
	}
	until := testClock().Now().Add(time.Hour).UTC().Truncate(time.Second)
	if err := f.store.ObserveAssistantState(t.Context(), req.Attempt, providerLimitTerminal(running, req, until.Format(time.RFC3339)), ""); err != nil {
		t.Fatalf("the provider limit terminal: %v", err)
	}
	st, err := f.store.Load(t.Context(), workID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Hold == nil || st.Hold.Reason != work.WorkHoldProviderLimit || st.Hold.UntilMs <= 0 || st.Hold.UntilMs > until.UnixMilli() {
		t.Fatalf("hold after the limit = %+v, want the provider limit no later than %v", st.Hold, until)
	}
	a := attemptOf(t, st, req.ExecutionRequestID)
	if a.Outcome != work.OutcomeFailed || a.FailureReason == "" {
		t.Fatalf("a turn that could write nowhere ended as %+v, want a failure the task goes on after", a)
	}
	if it, _ := st.Item(a.ItemID); it.State != work.ItemReady || it.Attempts != mustItem(t, before, a.ItemID).Attempts+1 {
		t.Fatalf("the task does not go on after the hold: %+v", it)
	}
}

// A terminal without the provider limit fails the attempt as before: no hold, and the attempt ends as failed.
func TestTerminalWithoutProviderLimitStillFailsTheAttempt(t *testing.T) {
	f := openAssistantFixture(t)
	input := f.accept(t, 1)
	req := f.reserve(t, input)
	running := f.observeRunning(t, req)
	if err := f.store.ObserveAssistantState(t.Context(), req.Attempt, providerLimitTerminal(running, req, ""), ""); err != nil {
		t.Fatalf("the failed terminal: %v", err)
	}
	st, err := f.store.Load(t.Context(), workID)
	if err != nil {
		t.Fatal(err)
	}
	if st.Hold != nil {
		t.Fatalf("a terminal without the limit held the work: %+v", st.Hold)
	}
	if a := attemptOf(t, st, req.ExecutionRequestID); a.Outcome != work.OutcomeFailed {
		t.Fatalf("attempt outcome = %q, want failed", a.Outcome)
	}
}

// A provider limit whose reset is not a time is refused, not read as no limit.
func TestProviderLimitWithANonTimeIsRefused(t *testing.T) {
	f := openAssistantFixture(t)
	input := f.accept(t, 1)
	req := f.reserve(t, input)
	running := f.observeRunning(t, req)
	err := f.store.ObserveAssistantState(t.Context(), req.Attempt, providerLimitTerminal(running, req, "tomorrow"), "")
	if !errors.Is(err, workleasev1.ErrInvalid) {
		t.Fatalf("a limit reset that is not RFC 3339: %v, want ErrInvalid", err)
	}
}

func mustItem(t *testing.T, st work.State, id string) work.Item {
	t.Helper()
	it, ok := st.Item(id)
	if !ok {
		t.Fatalf("no item %q", id)
	}
	return it
}
