package workruntime

import (
	"context"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// stallClock is a clock the test moves.
type stallClock struct{ now time.Time }

// Now returns the moment of the test.
func (c *stallClock) Now() time.Time { return c.now }

// stallProjector records the stall the push reports.
type stallProjector struct {
	fakeProjector
	stall *workstate.PushStall
}

// ReportPushStall keeps the report.
func (p *stallProjector) ReportPushStall(s workstate.PushStall) { p.stall = &s }

// ClearPushStall forgets it.
func (p *stallProjector) ClearPushStall(string) { p.stall = nil }

// TestARefusedPushWaitsLongerEachTimeAndReportsItsTail is IMPL-119: a push Core refuses is not sent again at once; the pause grows
// from one second to one minute, the report names the events held and the code, and a push that goes through ends both.
func TestARefusedPushWaitsLongerEachTimeAndReportsItsTail(t *testing.T) {
	rg := newRig()
	events := eventsWithPayload(3, 0)
	events[0].At = "2026-12-23T10:00:00Z"
	j := &fakeJournal{events: events, receipts: rg.st}
	p := &stallProjector{}
	refuse := pushReply{err: wire.NewError(wire.CodeInternal, "")}
	clock := &stallClock{now: time.Date(2026, 12, 23, 11, 0, 0, 0, time.UTC)}
	uc := NewPushEvents(rg.st, j, rg.registrar, p).WithRefusalBackoff(clock)
	push := func() {
		t.Helper()
		if _, err := uc.Execute(context.Background(), testWork().ID); err != nil {
			t.Fatalf("execute: %v", err)
		}
	}
	for i, pause := range []time.Duration{1, 2, 4, 8, 16, 32, 60, 60} {
		p.replies = []pushReply{refuse}
		push()
		if len(p.batches) != i+1 {
			t.Fatalf("refusal %d: %d pushes", i, len(p.batches))
		}
		clock.now = clock.now.Add(pause*time.Second - time.Millisecond)
		push()
		if len(p.batches) != i+1 {
			t.Fatalf("refusal %d: pushed again before %d seconds", i, pause)
		}
		clock.now = clock.now.Add(time.Millisecond)
	}
	want := workstate.PushStall{WorkID: testWork().ID, Events: 3, FirstSeq: 1, Since: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC), Code: "internal"}
	if p.stall == nil || *p.stall != want {
		t.Fatalf("stall = %+v, want %+v", p.stall, want)
	}
	push()
	if p.stall != nil || j.pushed != 3 {
		t.Fatalf("after a push that went through: stall %+v, pushed %d", p.stall, j.pushed)
	}
}

// TestAStallOfAnUnreadableTimeIsReportedAndEndsWithTheBinding is IMPL-119: an event whose own time is what Core cannot take still reports its
// stall, from the first refusal on; the record goes when the work turns out to be bound to another computer, however the push learns it.
func TestAStallOfAnUnreadableTimeIsReportedAndEndsWithTheBinding(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer error
	}{{"by the push", workstate.ErrBoundElsewhere}, {"by the registration", workstate.ErrBindingMismatch}} {
		t.Run(tc.name, func(t *testing.T) {
			for _, at := range []string{"not a time", "9999-12-31T23:00:00-05:00"} {
				rg := newRig()
				rg.register(t)
				events := eventsWithPayload(2, 0)
				events[0].At = at
				p := &stallProjector{}
				start := time.Date(2026, 12, 23, 11, 0, 0, 0, time.UTC)
				clock := &stallClock{now: start}
				uc := NewPushEvents(rg.st, &fakeJournal{events: events, receipts: rg.st}, rg.registrar, p).WithRefusalBackoff(clock)
				for range 2 {
					p.replies = []pushReply{{err: wire.NewError(wire.CodeInvalidRequest, "")}}
					if _, err := uc.Execute(context.Background(), testWork().ID); err != nil {
						t.Fatal(err)
					}
					clock.now = clock.now.Add(time.Minute)
				}
				if p.stall == nil || !p.stall.Since.Equal(start) || p.stall.Events != 2 || p.stall.FirstSeq != 1 {
					t.Fatalf("%q: stall %+v, want one since the first refusal", at, p.stall)
				}
				rg.registrar.elsewhere = true
				p.replies = []pushReply{{err: tc.answer}}
				if out, err := uc.Execute(context.Background(), testWork().ID); err != nil || !out.Blocked || p.stall != nil {
					t.Fatalf("%q: %+v, %v, stall %+v", at, out, err, p.stall)
				}
			}
		})
	}
}
