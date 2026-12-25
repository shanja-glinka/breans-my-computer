package hostworker

import "testing"

// TestLiveCountCountsTheSessionsOfThePrincipal checks the rule of LiveCount (IMPL-059 B10b): a session
// counts for the principal it was started for, a bound session for its bound principal, and a session
// with no principal recorded counts for any principal.
func TestLiveCountCountsTheSessionsOfThePrincipal(t *testing.T) {
	t.Parallel()
	m, _ := startManager(t)
	if got := m.LiveCount("mac-codex"); got != 0 {
		t.Fatalf("no session, no live count: %d", got)
	}
	m.mu.Lock()
	// A personal session: not bound, its principal is the one its start recorded.
	m.keys["personal-a"] = &keyState{Key: "personal-a", Workspace: "personal-a"}
	m.starts["personal-a"] = startArgs{principal: "mac-codex"}
	// A bound session of another principal on a shared host.
	m.keys["bound-b"] = &keyState{Key: "bound-b", Workspace: "bound-b", Principal: "viena-codex"}
	// A restored session: no principal recorded anywhere.
	m.keys["restored-c"] = &keyState{Key: "restored-c", Workspace: "restored-c"}
	m.mu.Unlock()
	for principal, want := range map[string]int{"mac-codex": 2, "viena-codex": 2, "nobody": 1} {
		if got := m.LiveCount(principal); got != want {
			t.Fatalf("LiveCount(%q) = %d, want %d", principal, got, want)
		}
	}
}
