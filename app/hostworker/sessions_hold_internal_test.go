package hostworker

import "testing"

// TestSessionsHoldDecision checks every branch of the rule that decides whether live work sessions hold a requested switch,
// before and after the drain (IMPL-059 B15c).
func TestSessionsHoldDecision(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		view    sessionsView
		drained bool
		want    string
	}{
		{"runtime unreadable", sessionsView{Known: false, Count: 3}, false, ReasonSessionsUnknown},
		{"no session", sessionsView{Known: true}, true, ""},
		{"unscoped holds before the ceiling", sessionsView{Known: true, Count: 1, Unscoped: true, BeforeCeiling: true}, false, ReasonSessionsUnscoped},
		{"unscoped holds past the ceiling even when idle", sessionsView{Known: true, Count: 1, Unscoped: true, Idle: true, IdleKnown: true}, true, ReasonSessionsUnscoped},
		{"young request waits for a live session", sessionsView{Known: true, Count: 1, BeforeCeiling: true}, false, ReasonLiveSessions},
		{"past ceiling before the drain goes on to the drain", sessionsView{Known: true, Count: 1}, false, ""},
		{"past ceiling, idle unknown after the drain", sessionsView{Known: true, Count: 1}, true, ReasonSessionsUnknown},
		{"past ceiling, busy after the drain", sessionsView{Known: true, Count: 1, Idle: false, IdleKnown: true}, true, ReasonLiveSessions},
		{"past ceiling, proven idle after the drain", sessionsView{Known: true, Count: 1, Idle: true, IdleKnown: true}, true, ""},
	}
	for _, c := range cases {
		if got := sessionsHold(c.view, c.drained); got != c.want {
			t.Errorf("%s: sessionsHold = %q, want %q", c.name, got, c.want)
		}
	}
}
