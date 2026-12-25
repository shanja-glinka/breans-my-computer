package hostworker

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
)

// Default timings of the scope watch (IMPL-077 G40, D-173 item 7).
const (
	defaultScopeInterval = time.Minute
	defaultScopeMinGap   = 10 * time.Second
	defaultScopeCeiling  = time.Hour
)

// ScopeState is the owner's control state of a computer that the scope answer carries; only an active computer is
// applied: a revoked or switched-off one has no provider set to follow.
const ScopeState = "active"

// ScopeReading is what the Orchestrator says about the providers this computer is approved for now: the executors of
// its scope and the owner's control state.
type ScopeReading struct {
	// Executors is the approved provider set; empty for a computer connected with its program alone.
	Executors []string
	// State is the owner's control state: active, disconnected or revoked.
	State string
}

// ScopeAttempts remembers, across the restarts the watch asks for, how many were asked for one target set, so a target the
// launcher cannot reach (a server that answers differently from what the launcher can use, a set narrowed by the owner's own
// BREANS_EXECUTORS) ends in a bounded number of restarts and not in a loop.
type ScopeAttempts interface {
	// Count is the number of restarts asked for exactly this target set.
	Count(target []string) int
	// Record notes one more restart for this target set; any other target is forgotten. It must be durable when it returns nil:
	// the watch restarts only after a successful Record, so a count that cannot be kept never becomes a restart loop.
	Record(target []string) error
	// Clear forgets every attempt: the running set is the approved one.
	Clear()
}

// defaultScopeAttempts bounds the restarts asked for one unchanged target.
const defaultScopeAttempts = 3

// ScopeWatch makes a change of the provider set that the owner made in «My computer» take effect without a command on the
// computer (IMPL-077 G40, D-173 item 7). The running set is what the launcher started the program with
// (HOST_PERSONAL_EXECUTOR, passed as Baseline): every reading that differs from it asks the shim for a restart with
// [ExitRestart], and the launcher then starts the program with the new set, installs the checked CLI copy of a new
// provider and registers it. A watch that is not seeded takes its first reading as the running set. The reading is the signed scope request of D-173: nothing about the authentication or the
// refusal of the Orchestrator changes, and no state is taken from the answer except the set itself.
//
// A restart waits for accepted work like a release switch does (SafeMoment): a turn is never interrupted, live work sessions
// hold it for the ceiling, and the gate is closed only for the moment of the drain. A reading that fails, or one of a computer
// that is not active, changes nothing.
type ScopeWatch struct {
	// Read asks the Orchestrator for the approved set, signed with this computer's key.
	Read func(ctx context.Context) (ScopeReading, error)
	// Baseline is the set the program runs with; it counts only when Seeded.
	Baseline []string
	// Seeded says Baseline is known. Without it the first reading is taken as the running set.
	Seeded bool
	// Attempts bounds the restarts asked for one target; nil does not bound them.
	Attempts ScopeAttempts
	// MaxAttempts is that bound; zero means three.
	MaxAttempts int
	// Gate is the admission barrier of the worker; nil admits everything.
	Gate *Gate
	// Assistant holds inputs that can outlive the command that queued them.
	Assistant *AssistantLoops
	// Sessions reports the work sessions; nil on a host without them.
	Sessions SessionState
	// Unscoped is true when live sessions cannot be scoped under a systemd unit (see SafeMoment).
	Unscoped bool
	// Finish asks the process to end with the code; it is called once, when the restart is decided.
	Finish func(code int)
	// Wake asks for a reading now: the worker sends on it when the Orchestrator refused its registration, which is how a
	// removed provider shows itself. Readings are at least MinGap apart whatever the wake.
	Wake <-chan struct{}
	// Interval is the time between readings; zero means one minute.
	Interval time.Duration
	// MinGap is the least time between two readings; zero means ten seconds.
	MinGap time.Duration
	// Drain is how long accepted work may take to end; zero means five minutes.
	Drain time.Duration
	// Ceiling is how long live work sessions hold a restart; zero means one hour.
	Ceiling time.Duration
	// Now is the clock; nil uses time.Now.
	Now func() time.Time
	// After returns a channel that fires after the duration; nil uses time.After.
	After func(time.Duration) <-chan time.Time
	// Log receives what a reading cannot report otherwise; nil discards it.
	Log *slog.Logger
}

// Run reads at once and then on every interval or wake until the restart is asked or ctx ends.
func (s ScopeWatch) Run(ctx context.Context) {
	baseline, known := normalizedSet(s.Baseline), s.Seeded
	var differs time.Time
	var last time.Time
	var exhausted, blocked string
	first := true
	// early is the wait left to the next allowed reading after a wake that came inside the gap: the wake is kept, not dropped.
	var early time.Duration
	for {
		if !first {
			wait := s.interval()
			if early > 0 {
				wait, early = early, 0
			}
			select {
			case <-ctx.Done():
				return
			case <-s.after(wait):
			case <-s.Wake:
			}
		}
		first = false
		now := s.now()
		if !last.IsZero() && now.Sub(last) < s.minGap() {
			early = s.minGap() - now.Sub(last)
			continue
		}
		last = now
		reading, err := s.Read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.debug(ctx, "the approved providers could not be read", err)
			continue
		}
		if reading.State != ScopeState {
			continue
		}
		set := normalizedSet(reading.Executors)
		switch {
		case !known:
			baseline, known = set, true
		case slices.Equal(set, baseline):
			differs, exhausted, blocked = time.Time{}, "", ""
			if s.Attempts != nil {
				s.Attempts.Clear()
			}
		default:
			if s.Attempts != nil && s.Attempts.Count(set) >= s.maxAttempts() {
				if key := "set:" + strings.Join(set, ","); exhausted != key {
					exhausted = key
					s.warn(ctx, "the providers of this computer were not applied by the restarts asked for; the manual restart is left", slog.Any("approved", set), slog.Any("running", baseline))
				}
				continue
			}
			if differs.IsZero() {
				differs = now
				s.info(ctx, "the providers of this computer were changed in the panel; the program restarts to apply them", slog.Any("approved", set), slog.Any("running", baseline))
			}
			// The prefix keeps the empty set (a computer with its program alone) apart from «no target recorded yet».
			key := "set:" + strings.Join(set, ",")
			if blocked == key {
				continue
			}
			asked, err := s.apply(ctx, now, differs, set)
			if err != nil {
				// Nothing is restarted: the worker runs on with the set it has, and this target is not tried again until it changes.
				blocked = key
				s.warn(ctx, "the providers of this computer cannot be applied by a restart; the manual restart is left", slog.Any("error", err), slog.Any("approved", set))
				continue
			}
			if asked {
				return
			}
		}
	}
}

// apply asks for the restart when nothing accepted is running, and reports whether it did. It drains the gate only while it
// holds the claim of the gate (see [Gate.Claim]); unless it asked for the restart, the claim is given back and the gate is
// open when apply returns, and once it asked, the gate is sealed.
func (s ScopeWatch) apply(ctx context.Context, now, since time.Time, target []string) (bool, error) {
	if !s.Gate.Claim() {
		return false, nil
	}
	asked := false
	defer func() {
		if !asked {
			s.Gate.Unclaim()
		}
	}()
	if s.Gate.Busy() > 0 {
		return false, nil
	}
	if sessionsHold(s.sessionsView(ctx, now, since, false), false) != "" {
		return false, nil
	}
	if !s.Gate.drainForRestart(ctx, s.drainWait(), s.Assistant) {
		return false, nil
	}
	// With the barrier closed nothing new is admitted: idleness is proven now, and a session that starts meanwhile is seen.
	if sessionsHold(s.sessionsView(ctx, now, since, true), true) != "" {
		s.Gate.Open()
		return false, nil
	}
	// The attempt is kept before the restart is committed to: when it cannot be kept, the bound could not hold across restarts,
	// so the worker keeps running (gate open, claim given back) and the caller is told.
	if s.Attempts != nil {
		if err := s.Attempts.Record(target); err != nil {
			s.Gate.Open()
			return false, fmt.Errorf("keep the restart attempt: %w", err)
		}
	}
	asked = true
	s.Gate.Seal()
	if s.Finish != nil {
		s.Finish(ExitRestart)
	}
	return true, nil
}

// sessionsView reads the work sessions the way SafeMoment does; the ceiling counts from the first reading that differed.
func (s ScopeWatch) sessionsView(ctx context.Context, now, since time.Time, drained bool) sessionsView {
	v := sessionsView{Known: true, Unscoped: s.Unscoped, BeforeCeiling: now.Before(since.Add(s.ceiling()))}
	if s.Sessions != nil {
		v.Count, v.Known = s.Sessions.RuntimeCount(ctx)
	}
	if drained && v.Known && v.Count > 0 && !v.Unscoped && !v.BeforeCeiling {
		v.Idle, v.IdleKnown = s.Sessions.Idle(ctx)
	}
	return v
}

// normalizedSet is the executors sorted and without repeats: the order of a set is the order of its scope, not part of
// what the owner chose, so only a different membership restarts the program.
func normalizedSet(executors []string) []string {
	out := slices.Clone(executors)
	slices.Sort(out)
	return slices.Compact(out)
}

func (s ScopeWatch) debug(ctx context.Context, msg string, err error) {
	if s.Log != nil {
		s.Log.DebugContext(ctx, msg, slog.Any("error", err))
	}
}

func (s ScopeWatch) warn(ctx context.Context, msg string, attrs ...any) {
	if s.Log != nil {
		s.Log.WarnContext(ctx, msg, attrs...)
	}
}

func (s ScopeWatch) maxAttempts() int {
	if s.MaxAttempts > 0 {
		return s.MaxAttempts
	}
	return defaultScopeAttempts
}

func (s ScopeWatch) info(ctx context.Context, msg string, attrs ...any) {
	if s.Log != nil {
		s.Log.InfoContext(ctx, msg, attrs...)
	}
}

func (s ScopeWatch) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s ScopeWatch) after(d time.Duration) <-chan time.Time {
	if s.After != nil {
		return s.After(d)
	}
	return time.After(d)
}

func (s ScopeWatch) interval() time.Duration {
	if s.Interval > 0 {
		return s.Interval
	}
	return defaultScopeInterval
}

func (s ScopeWatch) minGap() time.Duration {
	if s.MinGap > 0 {
		return s.MinGap
	}
	return defaultScopeMinGap
}

func (s ScopeWatch) drainWait() time.Duration {
	if s.Drain > 0 {
		return s.Drain
	}
	return defaultDrainWait
}

func (s ScopeWatch) ceiling() time.Duration {
	if s.Ceiling > 0 {
		return s.Ceiling
	}
	return defaultScopeCeiling
}
