package hostworker

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"time"
)

// Schedule of the background update check on a personal computer (IMPL-059 B15c): the first check comes within
// FirstCheckWindow after a start, and the later ones AutoCheckBase apart, varied by ±20%.
const (
	// FirstCheckWindow bounds the delay of the first background check after a start.
	FirstCheckWindow = 10 * time.Minute
	// AutoCheckBase is the mean interval between background checks.
	AutoCheckBase = 6 * time.Hour
)

// NextAutoCheck returns the delay before the next background check. The first delay is r of FirstCheckWindow; a later one
// is AutoCheckBase scaled by 0.8 + 0.4·r. r is a uniform number in [0, 1); values outside it are clamped.
func NextAutoCheck(first bool, r float64) time.Duration {
	r = min(max(r, 0), 1)
	if first {
		return time.Duration(r * float64(FirstCheckWindow))
	}
	return time.Duration(float64(AutoCheckBase) * (0.8 + 0.4*r))
}

// minRetryDelay is the shortest wait before a retry that is already due, so that a passed retry time never turns the loop
// into a busy one.
const minRetryDelay = time.Second

// AutoCheck runs the background update check on the schedule of NextAutoCheck until ctx ends. A check that defers its
// release returns the time of the next attempt (the retry backoff of a failed payload), and the schedule waits for the
// earlier of that time and the next periodic check (IMPL-059 B15c). The check itself decides whether automatic updates are
// on; a failed check is logged and the schedule goes on.
type AutoCheck struct {
	// Wake receives version refusals from either poll. A nil channel keeps the periodic schedule.
	Wake <-chan struct{}
	// Check runs one background check. retryAt is the earliest time of the next attempt of the same release; it is the zero
	// time when the check asks for no earlier attempt.
	Check func(ctx context.Context) (retryAt time.Time, err error)
	// Rand returns a uniform number in [0, 1); nil uses math/rand.
	Rand func() float64
	// After returns a channel that fires after the duration; nil uses time.After.
	After func(time.Duration) <-chan time.Time
	// Now is the clock that the retry times are compared with; nil uses time.Now.
	Now func() time.Time
	// Log receives the failures of a check; nil discards them.
	Log *slog.Logger
}

// Run runs the checks until ctx ends.
func (a AutoCheck) Run(ctx context.Context) {
	first := true
	var retryAt, nextWake time.Time
	for {
		delay := NextAutoCheck(first, a.rand())
		first = false
		if !retryAt.IsZero() {
			delay = min(delay, max(retryAt.Sub(a.now()), minRetryDelay))
		}
		if !a.wait(ctx, delay, nextWake) {
			return
		}
		var err error
		retryAt, err = a.Check(ctx)
		// Publication may lag behind the new floor. Limit extra checks and
		// respect the updater's own backoff after a failed download.
		nextWake = a.now().Add(time.Minute)
		if retryAt.After(nextWake) {
			nextWake = retryAt
		}
		if err != nil {
			logIfRunning(ctx, a.Log, "background update check failed", err)
		}
	}
}

// wait keeps the original timer running while duplicate wake hints arrive.
func (a AutoCheck) wait(ctx context.Context, delay time.Duration, nextWake time.Time) bool {
	timer := a.after(delay)
	wake := a.Wake
	for {
		select {
		case <-ctx.Done():
			return false
		case <-timer:
			return true
		case _, ok := <-wake:
			if !ok {
				wake = nil
			} else if !a.now().Before(nextWake) {
				return true
			}
		}
	}
}

func (a AutoCheck) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a AutoCheck) rand() float64 {
	if a.Rand != nil {
		return a.Rand()
	}
	return rand.Float64() //nolint:gosec // jitter of a schedule, not a secret
}

func (a AutoCheck) after(d time.Duration) <-chan time.Time {
	if a.After != nil {
		return a.After(d)
	}
	return time.After(d)
}
