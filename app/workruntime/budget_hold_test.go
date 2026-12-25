package workruntime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestWaitingReasonKnowsTheServiceBudget: the answer of Core that the daily budget of the service runs is used up (OQ-33)
// is a reason of the closed set with its canonical moment, from the report or from the error; a moment of another form is
// none, so nothing is recorded or waited for.
func TestWaitingReasonKnowsTheServiceBudget(t *testing.T) {
	cases := []struct {
		report string
		err    error
		want   string
	}{
		{"service_budget_work:2026-11-05T15:40:00Z", nil, "service_budget_work:2026-11-05T15:40:00Z"},
		{"", errors.New("not accepted (service_budget_owner:2026-11-06T00:00:00Z)"), "service_budget_owner:2026-11-06T00:00:00Z"},
		{"service_budget_work:2026-11-05T25:40:00Z", nil, ""},
		{"service_budget_work:2026-11-05", nil, ""},
		{"service_budget_team:2026-11-05T15:40:00Z", nil, ""},
	}
	for _, c := range cases {
		got := waitingReason(c.report, c.err)
		if got != c.want {
			t.Errorf("waitingReason(%q, %v) = %q, want %q", c.report, c.err, got, c.want)
		}
		if until, ok := budgetPausedUntil(got); ok != (c.want != "") || (ok && until <= 0) {
			t.Errorf("budgetPausedUntil(%q) = %d %v", got, until, ok)
		}
	}
}

// TestServiceBudgetPauseIsRecordedAndNotAskedAgainBeforeItsMoment: a turn Core paused by the budget of the service runs
// (OQ-33) keeps the detail of the pause with its moment in the work, so the owner reads until when it waits; the request is
// not sent to Core again on the passes before that moment, and is sent once the moment has come. Without the clock of the
// host nothing is skipped.
func TestServiceBudgetPauseIsRecordedAndNotAskedAgainBeforeItsMoment(t *testing.T) {
	ctx := context.Background()
	const detail = "service_budget_work:2026-11-05T15:40:00Z"
	r := newRig()
	clock := &stepClock{now: time.Date(2026, 11, 5, 15, 0, 0, 0, time.UTC)}
	notes := NewNotes()
	r.deliver.WithNotes(notes).WithClock(clock)
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build")
	r.schedule(t)
	exec := r.execOf(t, "item-1")
	r.exec.startStatus, r.exec.reason = workstate.ExecutionPending, detail

	if res, err := r.deliver.Execute(ctx); err != nil || len(res.Failed) != 1 || !strings.Contains(res.Failed[0].Err, detail) {
		t.Fatalf("paused pass: %+v %v", res.Failed, err)
	}
	if got := r.item(t, "item-1"); got.State != work.ItemRunning || got.WaitDetail != detail || got.Attempts != 0 {
		t.Fatalf("item after the pause = %+v, want running with the detail and no attempt spent", got)
	}
	if notes.Reason(exec) != detail || notes.PausedUntil(exec) != time.Date(2026, 11, 5, 15, 40, 0, 0, time.UTC).UnixMilli() {
		t.Fatalf("notes = %q until %d", notes.Reason(exec), notes.PausedUntil(exec))
	}
	calls := len(r.exec.started)
	applies := r.st.applies

	// Before the moment the passes ask Core nothing and write nothing.
	for _, at := range []time.Time{time.Date(2026, 11, 5, 15, 1, 0, 0, time.UTC), time.Date(2026, 11, 5, 15, 39, 59, 0, time.UTC)} {
		clock.now = at
		res, err := r.deliver.Execute(ctx)
		if err != nil || len(res.Failed) != 1 || !strings.Contains(res.Failed[0].Err, "paused by the service budget until 2026-11-05T15:40:00Z") {
			t.Fatalf("pass at %s: %+v %v", at, res.Failed, err)
		}
	}
	if len(r.exec.started) != calls || r.st.applies != applies {
		t.Fatalf("a pass before the moment asked Core %d more times and wrote %d changes", len(r.exec.started)-calls, r.st.applies-applies)
	}

	// At the moment the request goes to Core again; once accepted, the pause is released in the work and forgotten.
	clock.now = time.Date(2026, 11, 5, 15, 40, 0, 0, time.UTC)
	r.exec.startStatus, r.exec.reason = "", ""
	delete(r.exec.known, exec)
	if res, err := r.deliver.Execute(ctx); err != nil || len(res.Failed) != 0 {
		t.Fatalf("pass at the moment: %+v %v", res.Failed, err)
	}
	if len(r.exec.started) != calls+1 || r.item(t, "item-1").WaitDetail != "" || notes.PausedUntil(exec) != 0 {
		t.Fatalf("after the moment: calls %d, item %+v, until %d", len(r.exec.started)-calls, r.item(t, "item-1"), notes.PausedUntil(exec))
	}
}

// TestServiceBudgetPauseWithoutAClockAsksEveryPass: a host without a clock cannot tell the moment, so it skips nothing.
func TestServiceBudgetPauseWithoutAClockAsksEveryPass(t *testing.T) {
	ctx := context.Background()
	r := newRig()
	r.deliver.WithNotes(NewNotes())
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build")
	r.schedule(t)
	r.exec.startStatus, r.exec.reason = workstate.ExecutionPending, "service_budget_owner:2026-11-05T15:40:00Z"
	for range 2 {
		if _, err := r.deliver.Execute(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.exec.started) != 2 {
		t.Fatalf("starts = %d, want one each pass", len(r.exec.started))
	}
}
