package hostworker_test

import (
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// TestSafeMomentDefersBusySessionsPastTheCeiling checks that a live session that is past its ceiling but not proven idle keeps
// the release waiting: nothing is switched, nothing is ended, and the gate is open again.
func TestSafeMomentDefersBusySessionsPastTheCeiling(t *testing.T) {
	t.Parallel()
	l := safeLayout(t)
	requestAged(t, l, time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC).Add(-25*time.Hour))
	gate := hostworker.NewGate()
	var exits []int
	busy := fakeSessions{n: 1, known: true, idle: false, idleKnown: true}
	if check(newMoment(l, gate, busy, &exits)) || len(exits) != 0 {
		t.Fatal("a release was switched under a session that is not idle")
	}
	if state, reason := statusOf(t, l); state != "deferred" || reason != hostworker.ReasonLiveSessions {
		t.Fatalf("status = %s/%s, want deferred/live_sessions", state, reason)
	}
	if gate.Closed() {
		t.Fatal("the gate stayed closed while the release waited")
	}
}

// TestSafeMomentDefersWhenIdleIsUnknown checks that a session whose idleness cannot be read holds the switch past the ceiling.
func TestSafeMomentDefersWhenIdleIsUnknown(t *testing.T) {
	t.Parallel()
	l := safeLayout(t)
	requestAged(t, l, time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC).Add(-25*time.Hour))
	var exits []int
	unknown := fakeSessions{n: 1, known: true, idleKnown: false}
	if check(newMoment(l, hostworker.NewGate(), unknown, &exits)) || len(exits) != 0 {
		t.Fatal("a release was switched while idleness was unknown")
	}
	if _, reason := statusOf(t, l); reason != hostworker.ReasonSessionsUnknown {
		t.Fatalf("reason = %s, want sessions_unknown", reason)
	}
}

// TestSafeMomentUnscopedSessionsHoldPastTheCeiling checks that sessions which cannot be scoped under a systemd unit hold the
// switch for as long as they live, even past the ceiling and even when idle: a restart would end them.
func TestSafeMomentUnscopedSessionsHoldPastTheCeiling(t *testing.T) {
	t.Parallel()
	l := safeLayout(t)
	requestAged(t, l, time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC).Add(-25*time.Hour))
	gate := hostworker.NewGate()
	var exits []int
	moment := newMoment(l, gate, fakeSessions{n: 1, known: true, idle: true, idleKnown: true}, &exits)
	moment.Unscoped = true
	if check(moment) || len(exits) != 0 {
		t.Fatal("a release was switched under unscoped sessions")
	}
	if state, reason := statusOf(t, l); state != "deferred" || reason != hostworker.ReasonSessionsUnscoped {
		t.Fatalf("status = %s/%s, want deferred/sessions_unscoped", state, reason)
	}
	if gate.Closed() {
		t.Fatal("the gate stayed closed while the release waited")
	}
}

// TestSafeMomentUnscopedWithoutSessionsSwitches checks that the unscoped hold applies only while sessions live.
func TestSafeMomentUnscopedWithoutSessionsSwitches(t *testing.T) {
	t.Parallel()
	l := safeLayout(t)
	var exits []int
	moment := newMoment(l, hostworker.NewGate(), fakeSessions{known: true}, &exits)
	moment.Unscoped = true
	if !check(moment) || len(exits) != 1 {
		t.Fatalf("no switch with unscoped hosts and no sessions; exits=%v", exits)
	}
}
