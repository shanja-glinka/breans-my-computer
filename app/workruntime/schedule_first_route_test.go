package workruntime

import (
	"testing"
	"time"
)

// TestFirstRouteBackoffDoublesToOneMinuteAndStartsAgainWithARoute pins the backoff of the first Bridge grant of a Work with no route (IMPL-084
// C1): each unanswered ask waits twice as long as the one before, up to one minute; a route of the Work starts the backoff again at every,
// and another Work keeps its own backoff.
func TestFirstRouteBackoffDoublesToOneMinuteAndStartsAgainWithARoute(t *testing.T) {
	f := firstRoutes{every: time.Second}
	start := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	gaps := []int{1, 2, 4, 8, 16, 32, 60, 60}
	now := start
	for i, sec := range gaps {
		gap := time.Duration(sec) * time.Second
		if !f.due("work-1", now) {
			t.Fatalf("ask %d at +%v: not due, want due", i+1, now.Sub(start))
		}
		if f.due("work-1", now.Add(gap-time.Nanosecond)) {
			t.Fatalf("ask %d: due again before its backoff of %v ended", i+1, gap)
		}
		now = now.Add(gap)
	}
	if !f.due("work-2", now) {
		t.Fatal("another work without asks is not due")
	}
	f.forget("work-1")
	if !f.due("work-1", now) {
		t.Fatal("after a route the Work is not asked at once")
	}
	if f.due("work-1", now.Add(time.Second-time.Nanosecond)) {
		t.Fatal("after a route the first wait is not every")
	}
	if !f.due("work-1", now.Add(time.Second)) {
		t.Fatal("after a route the wait after the first ask is not every")
	}
}

// TestFirstRouteBackoffIsPerWork pins that a Work waiting for its grant does not hold back another Work.
func TestFirstRouteBackoffIsPerWork(t *testing.T) {
	f := firstRoutes{every: time.Second}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	if !f.due("work-a", now) {
		t.Fatal("work-a: first ask is not due")
	}
	if f.due("work-a", now.Add(time.Second-time.Nanosecond)) {
		t.Fatal("work-a: due again before its backoff of one second ended")
	}
	if !f.due("work-b", now) {
		t.Fatal("work-b is held back by the backoff of work-a")
	}
}
