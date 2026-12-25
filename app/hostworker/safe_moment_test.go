package hostworker_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

const testLabel = "0123456789ab"

// fakeSessions reports a fixed runtime state of the work sessions: n live ones, and the proof of their idleness.
type fakeSessions struct {
	n         int
	known     bool
	idle      bool
	idleKnown bool
}

func (f fakeSessions) RuntimeCount(context.Context) (int, bool) { return f.n, f.known }

func (f fakeSessions) Idle(context.Context) (idle, known bool) { return f.idle, f.idleKnown }

// safeLayout builds a program directory with the running release 1 and a complete candidate 2.
func safeLayout(t *testing.T) personalupdate.Layout {
	t.Helper()
	l := personalupdate.Layout{Home: t.TempDir()}.WithActivationKeys(testKeys())
	if err := l.Prepare(); err != nil {
		t.Fatal(err)
	}
	for _, serial := range []uint64{1, 2} {
		stageSigned(t, l, serial)
	}
	if err := os.Symlink(filepath.Join("versions", testLabel+"-1"), l.Current()); err != nil {
		t.Fatal(err)
	}
	if err := l.State().SetMaxSerial(1); err != nil {
		t.Fatal(err)
	}
	requestSigned(t, l, 2, false)
	return l
}

// requestAged dates the request file, so that the ceiling of a request can be tested.
func requestAged(t *testing.T, l personalupdate.Layout, at time.Time) {
	t.Helper()
	if err := os.Chtimes(filepath.Join(l.State().Dir, "update-requested"), at, at); err != nil {
		t.Fatal(err)
	}
}

// currentIs reports which release the current link names.
func currentIs(t *testing.T, l personalupdate.Layout) string {
	t.Helper()
	target, err := os.Readlink(l.Current())
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Base(target)
}

// statusOf returns the recorded state and reason.
func statusOf(t *testing.T, l personalupdate.Layout) (state, reason string) {
	t.Helper()
	s, err := l.State().Status()
	if err != nil || s == nil {
		t.Fatalf("status: %v %v", s, err)
	}
	return s.State, s.Reason
}

// newMoment returns a safe moment on the layout, with a fixed clock and a recorder for the exit.
func newMoment(l personalupdate.Layout, gate *hostworker.Gate, sessions hostworker.SessionState, exits *[]int) hostworker.SafeMoment {
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	return hostworker.SafeMoment{
		Layout: l, Gate: gate, Sessions: sessions,
		Finish: func(code int) { *exits = append(*exits, code) },
		Now:    func() time.Time { return now },
		// A running turn makes the drain wait; the tests wait for it briefly and then expect the release to keep waiting.
		Drain: 50 * time.Millisecond,
	}
}

// check runs one check of the safe moment and reports whether it switched.
func check(m hostworker.SafeMoment) bool {
	return m.Check(context.Background())
}

// TestSafeMomentNeverInterruptsARunningTurn checks that a turn that runs keeps the release waiting: the status says running,
// the gate stays open, and nothing is switched or ended.
func TestSafeMomentNeverInterruptsARunningTurn(t *testing.T) {
	t.Parallel()
	l := safeLayout(t)
	gate := hostworker.NewGate()
	turn, _ := gate.Enter("turn")
	var exits []int
	if check(newMoment(l, gate, nil, &exits)) {
		t.Fatal("a release was switched while a turn ran")
	}
	if state, reason := statusOf(t, l); state != "deferred" || reason != hostworker.ReasonRunning {
		t.Fatalf("status = %s/%s, want deferred/running", state, reason)
	}
	if gate.Closed() || len(exits) != 0 || currentIs(t, l) != testLabel+"-1" {
		t.Fatalf("closed=%v exits=%v current=%s: a running turn must not be touched", gate.Closed(), exits, currentIs(t, l))
	}
	turn.Leave()
}

// TestSafeMomentWaitsForABusyToolCall checks that an active work-session tool call blocks the switch like a turn does.
func TestSafeMomentWaitsForABusyToolCall(t *testing.T) {
	t.Parallel()
	l := safeLayout(t)
	gate := hostworker.NewGate()
	tool, _ := gate.Continue("tool")
	var exits []int
	if check(newMoment(l, gate, fakeSessions{known: true}, &exits)) || len(exits) != 0 {
		t.Fatal("a release was switched during a tool call")
	}
	if _, reason := statusOf(t, l); reason != hostworker.ReasonRunning {
		t.Fatalf("reason = %s, want running", reason)
	}
	tool.Leave()
	if !check(newMoment(l, gate, fakeSessions{known: true}, &exits)) {
		t.Fatal("the release did not switch once the tool call ended")
	}
}

// TestSafeMomentSwitchesWhenIdleAndAsksForTheExit checks the normal switch: the release becomes current and pending, the
// request is gone, and the exit status 75 is asked once, with the injected exit.
func TestSafeMomentSwitchesWhenIdleAndAsksForTheExit(t *testing.T) {
	t.Parallel()
	l := safeLayout(t)
	var exits []int
	moment := newMoment(l, hostworker.NewGate(), fakeSessions{known: true}, &exits)
	if !check(moment) {
		t.Fatal("no switch on an idle worker")
	}
	if currentIs(t, l) != testLabel+"-2" {
		t.Fatalf("current = %s, want the candidate", currentIs(t, l))
	}
	if p, err := l.State().Pending(); err != nil || p == nil || p.Serial != 2 {
		t.Fatalf("pending = %+v err=%v, want serial 2", p, err)
	}
	if _, _, requested, _ := l.State().Request(); requested {
		t.Fatal("the request is still recorded after the switch")
	}
	if len(exits) != 1 || exits[0] != hostworker.ExitRestart {
		t.Fatalf("exits = %v, want one exit with %d", exits, hostworker.ExitRestart)
	}
	if check(moment) || len(exits) != 1 {
		t.Fatal("a second check after the switch asked again")
	}
}

// TestSafeMomentKeepsLiveSessionsBeforeTheCeiling checks that a live work session holds an automatic request for a day, and
// that the gate stays open while it does.
func TestSafeMomentKeepsLiveSessionsBeforeTheCeiling(t *testing.T) {
	t.Parallel()
	l := safeLayout(t)
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	requestAged(t, l, now.Add(-time.Hour))
	gate := hostworker.NewGate()
	var exits []int
	if check(newMoment(l, gate, fakeSessions{n: 1, known: true}, &exits)) || len(exits) != 0 {
		t.Fatal("a release was switched under a live session before its ceiling")
	}
	if state, reason := statusOf(t, l); state != "deferred" || reason != hostworker.ReasonLiveSessions {
		t.Fatalf("status = %s/%s, want deferred/live_sessions", state, reason)
	}
	if gate.Closed() {
		t.Fatal("the gate stayed closed while the release waited")
	}
}

// TestSafeMomentAppliesIdleSessionsAfterTheCeiling checks that after the ceiling a live but idle session no longer holds the
// switch: the drain proves it idle, and the release is applied.
func TestSafeMomentAppliesIdleSessionsAfterTheCeiling(t *testing.T) {
	t.Parallel()
	l := safeLayout(t)
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	requestAged(t, l, now.Add(-25*time.Hour))
	var exits []int
	idle := fakeSessions{n: 1, known: true, idle: true, idleKnown: true}
	if !check(newMoment(l, hostworker.NewGate(), idle, &exits)) {
		t.Fatal("an idle live session after the 24 h ceiling still held the release")
	}
	if len(exits) != 1 || exits[0] != hostworker.ExitRestart {
		t.Fatalf("exits = %v", exits)
	}
}

// TestSafeMomentOwnerRequestHasAnHourCeiling checks the shorter ceiling of the owner's own request: after an hour the live
// session no longer holds it, while an automatic request of the same age still does.
func TestSafeMomentOwnerRequestHasAnHourCeiling(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	owner := safeLayout(t)
	if err := owner.State().SetVerifiedRequest(testLabel, 2, mustManifest(t, owner, 2), true); err != nil {
		t.Fatal(err)
	}
	requestAged(t, owner, now.Add(-2*time.Hour))
	var exits []int
	if !check(newMoment(owner, hostworker.NewGate(), fakeSessions{n: 1, known: true, idle: true, idleKnown: true}, &exits)) {
		t.Fatal("an owner request of two hours still waited for a live session")
	}

	auto := safeLayout(t)
	requestAged(t, auto, now.Add(-2*time.Hour))
	exits = nil
	if check(newMoment(auto, hostworker.NewGate(), fakeSessions{n: 1, known: true}, &exits)) || len(exits) != 0 {
		t.Fatal("an automatic request of two hours did not wait for a live session")
	}
}

// TestSafeMomentWaitsWhileTheRuntimeIsUnknown checks that an unreadable runtime defers the switch and keeps the gate open.
func TestSafeMomentWaitsWhileTheRuntimeIsUnknown(t *testing.T) {
	t.Parallel()
	l := safeLayout(t)
	gate := hostworker.NewGate()
	var exits []int
	if check(newMoment(l, gate, fakeSessions{known: false}, &exits)) || len(exits) != 0 {
		t.Fatal("a release was switched while the runtime was unknown")
	}
	if state, reason := statusOf(t, l); state != "deferred" || reason != hostworker.ReasonSessionsUnknown {
		t.Fatalf("status = %s/%s, want deferred/sessions_unknown", state, reason)
	}
	if gate.Closed() {
		t.Fatal("the gate stayed closed while the runtime was unknown")
	}
}

// TestSafeMomentFailedSwitchOpensTheGate checks that a candidate that cannot be made current is reported as failed, its
// request is dropped, and the gate is open again.
func TestSafeMomentFailedSwitchOpensTheGate(t *testing.T) {
	t.Parallel()
	l := safeLayout(t)
	if err := os.Remove(filepath.Join(l.Version(testLabel, 2), "complete")); err != nil {
		t.Fatal(err)
	}
	gate := hostworker.NewGate()
	var exits []int
	if check(newMoment(l, gate, fakeSessions{known: true}, &exits)) || len(exits) != 0 {
		t.Fatal("an incomplete release was switched to")
	}
	if state, reason := statusOf(t, l); state != "failed" || reason != hostworker.ReasonSwitchFailed {
		t.Fatalf("status = %s/%s, want failed/switch_failed", state, reason)
	}
	if gate.Closed() {
		t.Fatal("the gate stayed closed after a failed switch")
	}
	if _, _, requested, _ := l.State().Request(); requested {
		t.Fatal("the failed request is still recorded")
	}
}

// TestSafeMomentRunReturnsAfterTheSwitch checks the loop: it checks on its interval, and it ends once it has asked for the
// exit, so that a stop never waits for it.
func TestSafeMomentRunReturnsAfterTheSwitch(t *testing.T) {
	t.Parallel()
	l := safeLayout(t)
	var exits []int
	moment := newMoment(l, hostworker.NewGate(), fakeSessions{known: true}, &exits)
	moment.After = func(time.Duration) <-chan time.Time {
		ch := make(chan time.Time, 1)
		ch <- time.Time{}
		return ch
	}
	done := make(chan struct{})
	go func() {
		moment.Run(context.Background())
		close(done)
	}()
	waitFor(t, done, "the safe moment loop")
	if len(exits) != 1 {
		t.Fatalf("exits = %v", exits)
	}
}
