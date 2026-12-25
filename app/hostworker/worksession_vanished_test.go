package hostworker

import (
	"slices"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func vanishedFixture(t *testing.T, runtime *recordingStopRuntime) (*WorkSessions, *sessionCredentials) {
	t.Helper()
	root := t.TempDir()
	writeKey(t, root, map[string]any{"key": liveKey, "workspace": liveKey, "executor": "codex", "dir": "/d", "startedMs": 1, "principal": "h-codex"})
	credentials := &sessionCredentials{home: t.TempDir()}
	return sessionFixture(t, root, runtime, credentials), credentials
}

// A remembered session whose tmux server is gone (the runtime lists nothing) has its unit stopped
// by the stop-and-prove path. A missing proof holds the principal and keeps the state for the next
// attempt; a proven stop holds nothing and cleans the state. A repeated pass is idempotent.
func TestVanishedSessionWithAnUnprovenUnitHoldsThePrincipal(t *testing.T) {
	t.Parallel()
	runtime := &recordingStopRuntime{err: &ports.RecoveryError{Turn: liveKey}}
	m, credentials := vanishedFixture(t, runtime)
	m.reconcileVanished(t.Context(), []string{liveKey})
	if !slices.Equal(credentials.held["h-codex"], []string{liveKey}) {
		t.Fatalf("held %v: the unproven unit of a vanished session must hold its principal", credentials.held)
	}
	if m.key(liveKey) == nil {
		t.Fatal("the state of a session whose stop is unproven must stay for the next attempt")
	}
	// Another pass retries the stop and records the same obligation (the hold keeps a set of units).
	m.reconcileVanished(t.Context(), []string{liveKey})
	if m.key(liveKey) == nil || len(runtime.stops) != 2 || !slices.Equal(slices.Compact(credentials.held["h-codex"]), []string{liveKey}) {
		t.Fatalf("stops %v, held %v", runtime.stops, credentials.held)
	}
}

func TestVanishedSessionWithAProvenUnitIsCleanedAndHoldsNothing(t *testing.T) {
	t.Parallel()
	runtime := &recordingStopRuntime{}
	m, credentials := vanishedFixture(t, runtime)
	m.reconcileVanished(t.Context(), []string{liveKey})
	if len(credentials.held) != 0 {
		t.Fatalf("held %v: a proven stop holds nothing", credentials.held)
	}
	if m.key(liveKey) != nil || !slices.Equal(runtime.stops, []string{liveKey}) {
		t.Fatalf("state %v, stops %v: the session must be stopped once and its state cleaned", m.key(liveKey), runtime.stops)
	}
	m.reconcileVanished(t.Context(), []string{liveKey})
	if len(runtime.stops) != 1 {
		t.Fatalf("stops %v: a cleaned session is not stopped again", runtime.stops)
	}
}
