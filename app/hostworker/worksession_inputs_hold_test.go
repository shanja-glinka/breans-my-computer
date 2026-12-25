package hostworker

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// pasteFailRuntime is a runtime whose prompt is ready, whose paste fails with err (the adapter's
// stop-and-prove path ended the session and could not prove the unit) and whose Stop fails with
// stopErr.
type pasteFailRuntime struct {
	ports.WorkSessionRuntime
	err     error
	stopErr error
}

func (r pasteFailRuntime) List(context.Context) ([]orch.LiveWorkSession, error) { return nil, nil }
func (r pasteFailRuntime) Readiness(context.Context, string) (ports.InputReadiness, error) {
	return ports.InputReady, nil
}
func (r pasteFailRuntime) Deliver(context.Context, string) error                 { return r.err }
func (r pasteFailRuntime) Type(context.Context, string, []byte) error            { return r.err }
func (r pasteFailRuntime) Stop(context.Context, string) error                    { return r.stopErr }
func (r pasteFailRuntime) Pending(context.Context) (map[string]time.Time, error) { return nil, nil }
func (r pasteFailRuntime) DropPending(string)                                    {}

func unprovenPaste() error {
	return errors.Join(errors.New("work session program exited at start"), &ports.RecoveryError{Turn: legacyKey})
}

func rememberStart(m *WorkSessions) {
	m.mu.Lock()
	m.starts[legacyKey] = startArgs{args: ws1.StartArgs{SessionID: "s", Key: legacyKey, Executor: "codex", Profile: orch.WorkProfileRead, Task: "t", ResumeNativeID: "n"}, principal: "h-codex"}
	m.mu.Unlock()
}

// J2: the stop of a failed resume's session is the usual stop-and-prove path: an unproven
// stop holds the principal before the fallback gives up.
func TestFailedResumeFallbackWithAnUnprovenStopHoldsThePrincipal(t *testing.T) {
	t.Parallel()
	credentials := &sessionCredentials{home: t.TempDir()}
	m := sessionFixture(t, t.TempDir(), pasteFailRuntime{stopErr: &ports.RecoveryError{Turn: legacyKey}}, credentials)
	rememberStart(m)
	if m.restartFresh(t.Context(), legacyKey) {
		t.Fatal("a fallback whose stop is unproven must not start a new session")
	}
	if !slices.Equal(credentials.held["h-codex"], []string{legacyKey}) {
		t.Fatalf("held %v: the unproven stop of the failed resume must be recorded", credentials.held)
	}
}

// J4: the task delivery whose paste ended the session without a proof holds the principal.
func TestDeliverFailureWithAnUnprovenUnitHoldsThePrincipal(t *testing.T) {
	t.Parallel()
	credentials := &sessionCredentials{home: t.TempDir()}
	m := sessionFixture(t, t.TempDir(), pasteFailRuntime{err: unprovenPaste()}, credentials)
	rememberStart(m)
	m.deliver(t.Context(), legacyKey, 0)
	if !slices.Equal(credentials.held["h-codex"], []string{legacyKey}) {
		t.Fatalf("held %v: the unproven cleanup of a failed paste must be recorded", credentials.held)
	}
}

// J4: the same for a chat message typed into the session.
func TestTypeFailureWithAnUnprovenUnitHoldsThePrincipal(t *testing.T) {
	t.Parallel()
	credentials := &sessionCredentials{home: t.TempDir()}
	m := sessionFixture(t, t.TempDir(), pasteFailRuntime{err: unprovenPaste()}, credentials)
	rememberStart(m)
	in := &hostInput{CommandID: "c", Args: ws1.InputArgs{Key: legacyKey, Text: "hello"}, Status: ws1.InputQueued, Created: time.Now()}
	m.typeInput(t.Context(), in, map[string]time.Time{}, nil)
	if !slices.Equal(credentials.held["h-codex"], []string{legacyKey}) {
		t.Fatalf("held %v: the unproven cleanup of a failed paste must be recorded", credentials.held)
	}
}
