package hostworker

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
)

// Reasons that a personal update waits for, or fails with. The status carries one of them; the list is closed, and the
// owner's panel maps each one to a text (IMPL-059 B15c). The updater adds its own reasons: "running" while a check
// stages a release, "no_key", "trust", "origin" and "payload".
const (
	// ReasonRunning means accepted work (a turn, a message, a tool call) is still running.
	ReasonRunning = "running"
	// ReasonLiveSessions means a live work session may still be used and its ceiling has not passed.
	ReasonLiveSessions = "live_sessions"
	// ReasonSessionsUnknown means the runtime of the work sessions cannot be read, so nothing is switched.
	ReasonSessionsUnknown = "sessions_unknown"
	// ReasonSwitchFailed means the staged release could not be made current; the request is dropped.
	ReasonSwitchFailed = "switch_failed"
	// ReasonSessionsUnscoped means live work sessions cannot be scoped under a systemd unit, so a restart would end them, and
	// they hold the switch for as long as they live (IMPL-059 B15c).
	ReasonSessionsUnscoped = "sessions_unscoped"
)

// Default timings of the safe moment (IMPL-059 B15c).
const (
	defaultDrainWait     = 5 * time.Minute
	defaultCeiling       = 24 * time.Hour
	defaultManualCeiling = time.Hour
	defaultSafeInterval  = 30 * time.Second
)

// SessionState reports the work sessions of the host. RuntimeCount is the number of sessions the runtime holds; known is
// false when it cannot be read. Idle proves that the live sessions are idle; it is asked only after the gate drained.
type SessionState interface {
	RuntimeCount(ctx context.Context) (n int, known bool)
	Idle(ctx context.Context) (idle, known bool)
}

// sessionsView is what the work sessions show to a safe moment.
type sessionsView struct {
	// Count is the number of live sessions; Known is false when the runtime cannot be read.
	Count int
	Known bool
	// Unscoped is true when the sessions cannot be scoped under a systemd unit (IMPL-059 B15c).
	Unscoped bool
	// BeforeCeiling is true while the request is younger than the ceiling that releases live sessions.
	BeforeCeiling bool
	// Idle and IdleKnown are the proof of idleness, taken after the gate drained.
	Idle, IdleKnown bool
}

// sessionsHold decides whether live work sessions hold a requested switch (IMPL-059 B15c). It returns the reason that holds
// the switch, or "" when the switch may go on. Before the drain (drained false) only the listing decides: a live session
// holds the switch while it is unscoped or the request is young. After the drain, a live session that is past its ceiling
// lets the switch go on only when it is proven idle: no queued or pending message, no start task awaiting delivery, no
// session turn, no tool call. Anything unknown holds the switch.
func sessionsHold(v sessionsView, drained bool) string {
	switch {
	case !v.Known:
		return ReasonSessionsUnknown
	case v.Count == 0:
		return ""
	case v.Unscoped:
		return ReasonSessionsUnscoped
	case v.BeforeCeiling:
		return ReasonLiveSessions
	case !drained:
		return ""
	case !v.IdleKnown:
		return ReasonSessionsUnknown
	case !v.Idle:
		return ReasonLiveSessions
	}
	return ""
}

// SafeMoment switches to a staged release at a safe moment (IMPL-059 B15c; base r2 §4 and the r3 corrections). A release
// is staged as the update request of the state directory. The switch waits while accepted work runs (a turn, a message,
// a tool call): a turn is never interrupted, and the status says "running" meanwhile. It waits while the runtime of the
// work sessions is unknown, and while a live session may still be used: a day after an automatic request, an hour after
// the owner's own request. After the ceiling a live session is taken as idle only when the gate drains with no accepted
// work, which is the proof the sessions survive the restart in their own scopes. A switch records the release as
// pending, then calls Finish with ExitRestart; the caller ends the process through the shutdown order.
type SafeMoment struct {
	// Layout is the directory layout of the program.
	Layout personalupdate.Layout
	// Gate is the admission barrier of the worker; nil admits everything.
	Gate *Gate
	// Assistant holds inputs that can outlive the command that queued them.
	Assistant *AssistantLoops
	// Sessions reports the work sessions; nil on a host without them.
	Sessions SessionState
	// Unscoped is true when the live sessions cannot be scoped under a systemd unit: they then hold the switch while they live
	// (IMPL-059 B15c).
	Unscoped bool
	// Finish asks the process to end with the code. It is called once, after the switch is recorded.
	Finish func(code int)
	// Drain is how long accepted work may take to end; zero means five minutes.
	Drain time.Duration
	// Ceiling is how long an automatic request waits for live sessions; zero means 24 hours.
	Ceiling time.Duration
	// ManualCeiling is the same for the owner's own request; zero means one hour.
	ManualCeiling time.Duration
	// Interval is the time between checks; zero means 30 seconds.
	Interval time.Duration
	// Now is the clock; nil uses time.Now.
	Now func() time.Time
	// After returns a channel that fires after the duration; nil uses time.After.
	After func(time.Duration) <-chan time.Time
	// Log receives the failures that a check cannot report otherwise; nil discards them.
	Log *slog.Logger
}

// Run checks the request on every interval until a release is switched to or ctx ends.
func (s SafeMoment) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.after(s.interval()):
		}
		if s.Check(ctx) {
			return
		}
	}
}

// Check runs one check and reports whether it switched (and asked the process to end). Unless it switched, the gate is
// open when Check returns.
func (s SafeMoment) Check(ctx context.Context) bool {
	switched := false
	claimed := false
	defer func() {
		if claimed && !switched {
			s.Gate.Unclaim()
		}
	}()
	st := s.Layout.State()
	label, serial, requested, err := st.Request()
	if err != nil {
		s.warn(ctx, "update request unreadable", err)
		return false
	}
	if !requested {
		if s.Assistant != nil {
			s.Assistant.clearHandsUpdate()
		}
		return false
	}
	now := s.now()
	if s.current() == fmt.Sprintf("%s-%d", label, serial) {
		// The release already runs: the request is done, unless a newer one was recorded meanwhile.
		s.inState(ctx, "clear update request", func(st personalupdate.State) error {
			if !sameRequest(st, label, serial) {
				return nil
			}
			return st.ClearRequest()
		})
		return false
	}
	// The gate is drained by one restart path at a time: when the watch of the providers holds it, this check waits for the next
	// interval and never opens a gate that path has drained.
	if !s.Gate.Claim() {
		return false
	}
	claimed = true
	// Accepted work is never interrupted: the drain below waits for it, and an idle poll does not count as work (it ends with
	// the drain). The status says running while such work is in progress; if it outlasts the drain, the switch waits and the
	// barrier opens again.
	if s.Gate.Busy() > 0 {
		s.hold(ctx, now, ReasonRunning, label, serial)
	}
	if reason := s.sessionsVerdict(ctx, st, now, false); reason != "" {
		s.hold(ctx, now, reason, label, serial)
		return false
	}
	if s.Assistant != nil && !s.Assistant.updateHands(ctx, !now.Before(s.deadline(st, now))) {
		s.hold(ctx, now, ReasonRunning, label, serial)
		return false
	}
	if !s.Gate.drainForRestart(ctx, s.drainWait(), s.Assistant) {
		s.hold(ctx, now, ReasonRunning, label, serial)
		return false
	}
	// With the barrier closed nothing new is admitted: idleness is proven now, and a session that starts meanwhile is seen.
	if reason := s.sessionsVerdict(ctx, st, now, true); reason != "" {
		s.Gate.Open()
		s.hold(ctx, now, reason, label, serial)
		return false
	}
	// The switch is decided under the state lock, which the updater and the confirmation take too (IMPL-059 B15c): the request
	// is read again under it, so that a newer request staged meanwhile is kept and an old one is not switched to.
	lock, err := st.LockContext(ctx, "lock")
	if err != nil {
		s.Gate.Open()
		s.warn(ctx, "wait for the state lock", err)
		return false
	}
	if !sameRequest(st, label, serial) {
		_ = lock.Release()
		s.Gate.Open()
		return false
	}
	if err := personalupdate.Activate(s.Layout, label, serial, nil); err != nil {
		s.fail(st, now, label, serial, err)
		_ = lock.Release()
		s.Gate.Open()
		return false
	}
	if err := st.ClearRequest(); err != nil {
		s.warn(ctx, "clear update request", err)
	}
	if err := st.SetStatus(personalupdate.StatePending, "", label, serial, now); err != nil {
		s.warn(ctx, "record pending release", err)
	}
	_ = lock.Release()
	switched = true
	s.Gate.Seal()
	if s.Finish != nil {
		s.Finish(ExitRestart)
	}
	return true
}

// sameRequest reports whether the request that the state holds is the release that a check decided on.
func sameRequest(st personalupdate.State, label string, serial uint64) bool {
	l, sr, ok, err := st.Request()
	return err == nil && ok && l == label && sr == serial
}

// inState runs f under the state lock, which serializes the owners of the state directory: the updater, the confirmation
// and the safe moment (IMPL-059 B15c). A failure is logged as what, and the wait ends with ctx.
func (s SafeMoment) inState(ctx context.Context, what string, f func(st personalupdate.State) error) {
	st := s.Layout.State()
	lock, err := st.LockContext(ctx, "lock")
	if err != nil {
		s.warn(ctx, what, err)
		return
	}
	defer func() { _ = lock.Release() }()
	if err := f(st); err != nil {
		s.warn(ctx, what, err)
	}
}

// sessionsVerdict reads the work sessions and decides whether they hold the switch. drained is true once the gate drained,
// and only then is the idleness of live sessions asked for.
func (s SafeMoment) sessionsVerdict(ctx context.Context, st personalupdate.State, now time.Time, drained bool) string {
	v := sessionsView{Known: true, Unscoped: s.Unscoped, BeforeCeiling: now.Before(s.deadline(st, now))}
	if s.Sessions != nil {
		v.Count, v.Known = s.Sessions.RuntimeCount(ctx)
	}
	if drained && v.Known && v.Count > 0 && !v.Unscoped && !v.BeforeCeiling {
		v.Idle, v.IdleKnown = s.Sessions.Idle(ctx)
	}
	return sessionsHold(v, drained)
}

// deadline is the time after which live work sessions no longer hold a requested switch.
func (s SafeMoment) deadline(st personalupdate.State, now time.Time) time.Time {
	ceiling := s.ceiling()
	if manual, err := st.ManualRequest(); err == nil && manual {
		ceiling = s.manualCeiling()
	}
	at, ok, err := st.RequestedAt()
	if err != nil || !ok {
		at = now
	}
	return at.Add(ceiling)
}

// hold records that the staged release waits, and the reason, under the state lock.
func (s SafeMoment) hold(ctx context.Context, now time.Time, reason, label string, serial uint64) {
	s.inState(ctx, "record deferred release", func(st personalupdate.State) error {
		return st.SetStatus(personalupdate.StateDeferred, reason, label, serial, now)
	})
}

// fail records that the staged release cannot be switched to, and drops the request. The caller holds the state lock.
func (s SafeMoment) fail(st personalupdate.State, now time.Time, label string, serial uint64, err error) {
	s.warn(context.Background(), "switch to the staged release failed", err)
	if serr := st.SetStatus(personalupdate.StateFailed, ReasonSwitchFailed, label, serial, now); serr != nil {
		s.warn(context.Background(), "record failed release", serr)
	}
	if rerr := st.ClearRequest(); rerr != nil {
		s.warn(context.Background(), "clear update request", rerr)
	}
}

// current returns the name of the version directory that current points to, or "" when it cannot be read.
func (s SafeMoment) current() string {
	target, err := os.Readlink(s.Layout.Current())
	if err != nil {
		return ""
	}
	return filepath.Base(target)
}

// warn logs a failure of a check when a logger is set.
func (s SafeMoment) warn(ctx context.Context, msg string, err error) {
	if s.Log != nil {
		s.Log.WarnContext(ctx, msg, slog.Any("error", err))
	}
}

func (s SafeMoment) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s SafeMoment) after(d time.Duration) <-chan time.Time {
	if s.After != nil {
		return s.After(d)
	}
	return time.After(d)
}

func (s SafeMoment) interval() time.Duration {
	if s.Interval > 0 {
		return s.Interval
	}
	return defaultSafeInterval
}

func (s SafeMoment) drainWait() time.Duration {
	if s.Drain > 0 {
		return s.Drain
	}
	return defaultDrainWait
}

func (s SafeMoment) ceiling() time.Duration {
	if s.Ceiling > 0 {
		return s.Ceiling
	}
	return defaultCeiling
}

func (s SafeMoment) manualCeiling() time.Duration {
	if s.ManualCeiling > 0 {
		return s.ManualCeiling
	}
	return defaultManualCeiling
}
