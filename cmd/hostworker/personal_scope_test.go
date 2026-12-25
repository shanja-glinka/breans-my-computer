package main

import "testing"

// TestSessionsUnscopedDecision checks when the work sessions of a worker cannot be scoped under a systemd unit, so that a
// release switch must wait for them (IMPL-059 B15c). A foreground run and a scoped host are never affected.
func TestSessionsUnscopedDecision(t *testing.T) {
	t.Parallel()
	unit := func(key string) string {
		if key == "INVOCATION_ID" {
			return "f3a1c2"
		}
		return ""
	}
	none := func(string) string { return "" }
	const serviceCgroup = "0::/user.slice/user-501.slice/user@501.service/app.slice/agent-threads.service\n"
	const shellCgroup = "0::/user.slice/user-501.slice/session-4.scope\n"
	cases := []struct {
		name     string
		goos     string
		personal bool
		scoped   bool
		getenv   func(string) string
		cgroup   string
		want     bool
	}{
		{"systemd unit, no scope", "linux", true, false, unit, "", true},
		{"unit detected from the cgroup", "linux", true, false, none, serviceCgroup, true},
		{"foreground run", "linux", true, false, none, shellCgroup, false},
		{"scoped sessions are not affected", "linux", true, true, unit, serviceCgroup, false},
		{"shared host is not affected", "linux", false, false, unit, serviceCgroup, false},
		{"macOS is not affected", "darwin", true, false, unit, "", false},
	}
	for _, c := range cases {
		if got := sessionsUnscoped(c.goos, c.personal, c.scoped, c.getenv, c.cgroup); got != c.want {
			t.Errorf("%s: sessionsUnscoped = %v, want %v", c.name, got, c.want)
		}
	}
}
