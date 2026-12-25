package hostworker_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// TestNextAutoCheckBounds checks the schedule: the first check comes within ten minutes after a start, and the later ones
// are six hours apart ±20%.
func TestNextAutoCheckBounds(t *testing.T) {
	t.Parallel()
	cases := []struct {
		first bool
		r     float64
		want  time.Duration
	}{
		{true, 0, 0},
		{true, 0.5, 5 * time.Minute},
		{false, 0, 4*time.Hour + 48*time.Minute},
		{false, 0.5, 6 * time.Hour},
		{false, 1, 7*time.Hour + 12*time.Minute},
	}
	for _, c := range cases {
		if got := hostworker.NextAutoCheck(c.first, c.r); got != c.want {
			t.Errorf("NextAutoCheck(first=%v, r=%v) = %v, want %v", c.first, c.r, got, c.want)
		}
	}
	if got := hostworker.NextAutoCheck(true, 2); got > hostworker.FirstCheckWindow {
		t.Errorf("a first delay above the window: %v", got)
	}
}

// TestAutoCheckRunFollowsTheScheduleOnAFakeClock checks the loop on a fake clock: the first wait is the first delay, every
// later wait is a later delay, every wait is followed by one check, and the loop ends with its context.
func TestAutoCheckRunFollowsTheScheduleOnAFakeClock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var waits []time.Duration
	checks := 0
	auto := hostworker.AutoCheck{
		Rand: func() float64 { return 0.5 },
		After: func(d time.Duration) <-chan time.Time {
			waits = append(waits, d)
			if len(waits) == 4 {
				// The fourth wait never fires: the stop ends the loop before a fourth check.
				cancel()
				return nil
			}
			ch := make(chan time.Time, 1)
			ch <- time.Time{}
			return ch
		},
		Check: func(context.Context) (time.Time, error) {
			checks++
			return time.Time{}, errors.New("feed unavailable")
		},
	}
	done := make(chan struct{})
	go func() {
		auto.Run(ctx)
		close(done)
	}()
	waitFor(t, done, "the background check loop")
	// The fourth wait is recorded before the stop ends the loop; it has no check after it.
	want := []time.Duration{5 * time.Minute, 6 * time.Hour, 6 * time.Hour, 6 * time.Hour}
	if checks != 3 || len(waits) != len(want) {
		t.Fatalf("checks=%d waits=%v, want three checks and %d waits", checks, waits, len(want))
	}
	for i, d := range want {
		if waits[i] != d {
			t.Fatalf("wait %d = %v, want %v", i, waits[i], d)
		}
	}
}

// TestAutoCheckWaitsForTheRetryTimeOfADeferredRelease checks the retry of a failed payload on a fake clock: the next check
// comes at the retry time, not at the periodic interval, and after a clean check the periodic schedule resumes. A retry time
// that has already passed does not make a busy loop: it waits the shortest delay.
func TestAutoCheckWaitsForTheRetryTimeOfADeferredRelease(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	t0 := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	var waits []time.Duration
	call := 0
	auto := hostworker.AutoCheck{
		Rand: func() float64 { return 0.5 },
		Now:  func() time.Time { return t0 },
		After: func(d time.Duration) <-chan time.Time {
			waits = append(waits, d)
			if len(waits) == 4 {
				cancel()
				return nil
			}
			ch := make(chan time.Time, 1)
			ch <- time.Time{}
			return ch
		},
		Check: func(context.Context) (time.Time, error) {
			call++
			switch call {
			case 1:
				// A payload failed: the same release waits for its retry time, fifteen minutes on.
				return t0.Add(15 * time.Minute), errors.New("payload")
			case 2:
				// A retry time that has already passed: the next wait is the shortest one.
				return t0.Add(-time.Hour), nil
			default:
				return time.Time{}, nil
			}
		},
	}
	done := make(chan struct{})
	go func() {
		auto.Run(ctx)
		close(done)
	}()
	waitFor(t, done, "the background check loop")
	want := []time.Duration{5 * time.Minute, 15 * time.Minute, time.Second, 6 * time.Hour}
	if len(waits) != len(want) {
		t.Fatalf("waits=%v, want %v", waits, want)
	}
	for i, d := range want {
		if waits[i] != d {
			t.Fatalf("wait %d = %v, want %v", i, waits[i], d)
		}
	}
}

// TestAutoCheckWakesOnRefusal verifies a refusal before the first timer, repeated
// refusals during publication, and a payload retry that must not be bypassed.
func TestAutoCheckWakesOnRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		wake := make(chan struct{}, 1)
		checks := 0
		auto := hostworker.AutoCheck{
			Wake: wake,
			Rand: func() float64 { return 0.5 },
			Check: func(context.Context) (time.Time, error) {
				checks++
				if checks == 2 {
					return time.Now().Add(5 * time.Minute), nil
				}
				return time.Time{}, nil
			},
		}
		go auto.Run(ctx)
		hint := func(want int) {
			t.Helper()
			wake <- struct{}{}
			synctest.Wait()
			if checks != want {
				t.Fatalf("got %d checks, want %d", checks, want)
			}
		}
		hint(1)
		time.Sleep(time.Second)
		hint(1)
		time.Sleep(time.Minute)
		hint(2)
		time.Sleep(2 * time.Minute)
		hint(2)
		time.Sleep(3 * time.Minute)
		synctest.Wait()
		if checks != 3 {
			t.Fatalf("expected scheduled retry, got %d checks", checks)
		}
	})
}
