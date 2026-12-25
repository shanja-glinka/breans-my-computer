package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

const extKey = "a1b2c3d4e5f6a7b8"

// setAgentPhase makes the agent of key run again in its pane: the shell that took the pane is gone.
func setAgentPhase(rt *extRuntime, key string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	delete(rt.shell, key)
}

// sessionTransport is the current listener of key, read under toolMu.
func sessionTransport(m *WorkSessions, key string) *workToolTransport {
	m.toolMu.Lock()
	defer m.toolMu.Unlock()
	return m.tools[key]
}

// sessionState is the current state of key, read under mu.
func sessionState(m *WorkSessions, key string) *keyState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.keys[key]
}

// latestSession reports the session of key as the host reports it now, and drains the frames sent before.
func latestSession(t *testing.T, m *WorkSessions, out chan ws1.Frame) ws1.LiveSession {
	t.Helper()
	m.report(t.Context())
	var got ws1.Frame
	for drained := false; !drained; {
		select {
		case got = <-out:
		default:
			drained = true
		}
	}
	if len(got.Sessions) != 1 {
		t.Fatalf("the host reported %d sessions, want the one of the test", len(got.Sessions))
	}
	return got.Sessions[0]
}

// newExtSessionsFrom is a host process over the state of h with any profile source.
func newExtSessionsFrom(t *testing.T, h *extHost, src ports.WorkSessionProfileSource) *WorkSessions {
	t.Helper()
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: h.rt, Launcher: &profileLauncher{}, Link: nilLink{}, Root: h.root, OwnLogin: true, InputTimeout: time.Minute, QuestionGrace: time.Second,
		Env:        []string{"PATH=/bin"},
		Principals: []ports.PrincipalInfo{{ID: "laptop", AuthMode: "cli_login", Executors: []string{"codex"}}},
		WorkTools:  h.tools, ToolLink: stubToolLink{}, Profiles: src, RouteRecoveryBackoff: h.backoff,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// cancelSource answers every fetch with err and cancels the test context on the cancelAt-th call.
type cancelSource struct {
	mu       sync.Mutex
	calls    int
	err      error
	cancelAt int
	cancel   context.CancelFunc
}

func (s *cancelSource) WorkSessionProfile(context.Context, string, orch.WorkerProfileRef) (ports.WorkSessionProfile, error) {
	s.mu.Lock()
	s.calls++
	n := s.calls
	s.mu.Unlock()
	if n == s.cancelAt {
		s.cancel()
	}
	return ports.WorkSessionProfile{}, s.err
}

func (s *cancelSource) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// TestAgentRelaunchReinstallsTheRoutes: CLI, then shell, then the agent again in the same pane: the routes end with the shell and
// come back from the recorded snapshot once the agent runs again, on the same listener.
func TestAgentRelaunchReinstallsTheRoutes(t *testing.T) {
	t.Parallel()
	h, ref, snap := extFixture(t)
	src := &extSource{profile: snap}
	m := newExtSessions(t, h, src, nil)
	startExtSession(t, m, ref)
	session := h.tools.last()
	h.rt.setShell(extKey)
	m.reconcileVanishedAsync(t.Context(), m.rememberedKeys())
	if routes, closes, closedExternal, _ := session.state(); routes != nil || closes != 0 || closedExternal != 1 {
		t.Fatalf("the agent exited: routes=%v closes=%d closedExternal=%d, want the routes gone and the listener kept", routes, closes, closedExternal)
	}
	setAgentPhase(h.rt, extKey)
	m.reconcileVanishedAsync(t.Context(), m.rememberedKeys())
	m.recoveries.Wait()
	routes, closes, _, installs := session.state()
	if installs != 2 || closes != 0 || !slices.Equal(routes, []string{"docs", "tracker"}) {
		t.Fatalf("the agent runs again: installs=%d closes=%d routes=%v, want the routes installed again on the same listener", installs, closes, routes)
	}
	if src.count() != 2 {
		t.Fatalf("the snapshot was read %d times, want the start and the reinstall", src.count())
	}
}

// TestRecoveryWaitsForABusyKey: while a start, restart or stop of the key is in progress the recovery waits within its budget and
// does not end: when the operation leaves a live session behind, the routes are installed.
func TestRecoveryWaitsForABusyKey(t *testing.T) {
	t.Parallel()
	h, ref, snap := extFixture(t)
	h.backoff = 10 * time.Millisecond
	m := newExtSessions(t, h, &extSource{profile: snap}, nil)
	startExtSession(t, m, ref)
	src := &extSource{profile: snap}
	m2 := newExtSessions(t, h, src, nil)
	end := m2.beginKey(extKey)
	m2.startupWorkTools(t.Context())
	time.Sleep(60 * time.Millisecond)
	end()
	m2.recoveries.Wait()
	if routes, closes, _, installs := h.tools.last().state(); installs != 1 || closes != 0 || len(routes) != 2 {
		t.Fatalf("after the busy key: installs=%d closes=%d routes=%v, want the routes installed on the kept listener", installs, closes, routes)
	}
	if m2.reason(extKey) != "" || src.count() != 1 {
		t.Fatalf("after the busy key: reason=%q snapshots=%d", m2.reason(extKey), src.count())
	}
}

// TestUnavailableMarkOverridesTaskReasons: the permanent mark is reported after a CLI question, a task that was never delivered and
// the task's end: only the mark's own clearing would remove it, and nothing does.
func TestUnavailableMarkOverridesTaskReasons(t *testing.T) {
	t.Parallel()
	h, ref, snap := extFixture(t)
	m := newExtSessions(t, h, &extSource{profile: snap}, nil)
	startExtSession(t, m, ref)
	out := make(chan ws1.Frame, 16)
	m.mu.Lock()
	m.out = out
	m.mu.Unlock()
	m.markExternalUnavailable(t.Context(), extKey, sessionTransport(m, extKey), sessionState(m, extKey))
	for _, task := range []string{ReasonAwaitingUser, ReasonTaskNotDelivered, ""} {
		m.setReason(t.Context(), extKey, task)
		live := latestSession(t, m, out)
		if live.Reason != reasonExternalToolsUnavailable {
			t.Fatalf("task reason %q: the session reports %q, want %q", task, live.Reason, reasonExternalToolsUnavailable)
		}
		if task == ReasonAwaitingUser && !live.AwaitingInput {
			t.Fatal("a CLI question is not reported as awaiting input beside the mark")
		}
	}
}

// TestMarkAfterStopWritesNothing: a stop removes the session and its state file. A mark taken for the stopped session, through the
// listener and state it held, changes nothing and recreates no file.
func TestMarkAfterStopWritesNothing(t *testing.T) {
	t.Parallel()
	h, ref, snap := extFixture(t)
	m := newExtSessions(t, h, &extSource{profile: snap}, nil)
	startExtSession(t, m, ref)
	transport, gen := sessionTransport(m, extKey), sessionState(m, extKey)
	if err := m.stop(t.Context(), extKey); err != nil {
		t.Fatal(err)
	}
	m.markExternalUnavailable(t.Context(), extKey, transport, gen)
	if _, err := os.Stat(filepath.Join(m.keysDir(), extKey+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a mark after the stop recreated the state file: %v", err)
	}
	if gen.ExternalUnavailable {
		t.Fatal("a mark after the stop changed the state of the stopped session")
	}
}

// TestMarkOfAReplacedSessionIsRefused: a failed resume replaces the state of the key. A mark taken for the state the session had
// before the replacement is refused, so the new session is never marked by an old answer.
func TestMarkOfAReplacedSessionIsRefused(t *testing.T) {
	t.Parallel()
	h, ref, snap := extFixture(t)
	m := newExtSessions(t, h, &extSource{profile: snap}, nil)
	startExtSession(t, m, ref)
	transport, old := sessionTransport(m, extKey), sessionState(m, extKey)
	if !m.restartFresh(t.Context(), extKey) {
		t.Fatal("the session was not started anew")
	}
	if sessionState(m, extKey) == old {
		t.Fatal("the replacement kept the state of the old session")
	}
	m.markExternalUnavailable(t.Context(), extKey, transport, old)
	if sessionState(m, extKey).ExternalUnavailable {
		t.Fatal("the old generation marked the replaced session")
	}
}

// TestRefusedSnapshotIsPermanent: a refusal of the snapshot the Orchestrator sends through the real client (a digest that does not
// match, a secret it does not hold) marks the session after its first attempt, and no second read follows.
func TestRefusedSnapshotIsPermanent(t *testing.T) {
	t.Parallel()
	for _, code := range []orch.WorkerProfileCode{orch.WorkerProfileDigestMismatch, orch.WorkerProfileSecretMissing} {
		h, ref, snap := extFixture(t)
		m := newExtSessions(t, h, &extSource{profile: snap}, nil)
		startExtSession(t, m, ref)
		src := &extSource{err: orch.NewWorkerProfileError(code)}
		m2 := restartExtHost(t, h, src)
		m2.recoveries.Wait()
		if src.count() != 1 || !m2.externalMarked(extKey) {
			t.Fatalf("%s: snapshot reads=%d marked=%v, want one read and the mark", code, src.count(), m2.externalMarked(extKey))
		}
	}
}

// TestCancelDuringTheLastAttemptKeepsTheSession: a shutdown that cancels the context during the last attempt ends the recovery
// without a mark: the session is not disabled for good by a stop of the host.
func TestCancelDuringTheLastAttemptKeepsTheSession(t *testing.T) {
	t.Parallel()
	h, ref, snap := extFixture(t)
	m := newExtSessions(t, h, &extSource{profile: snap}, nil)
	startExtSession(t, m, ref)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	src := &cancelSource{err: errors.New("orchestrator unreachable"), cancelAt: externalRecoveryAttempts, cancel: cancel}
	m2 := newExtSessionsFrom(t, h, src)
	m2.startupWorkTools(ctx)
	m2.recoveries.Wait()
	if src.count() != externalRecoveryAttempts {
		t.Fatalf("the recovery made %d attempts, want the last one to run", src.count())
	}
	if m2.externalMarked(extKey) || m2.reason(extKey) != "" {
		t.Fatal("a cancelled recovery marked the session unavailable")
	}
}

// TestMarkRacingTheEndOfTheSessionLeavesNothing runs a mark against a stop, and against a replacement of the session, many times over:
// the state file of a stopped session is never recreated, and a replaced session is never marked by the state it had before.
func TestMarkRacingTheEndOfTheSessionLeavesNothing(t *testing.T) {
	t.Parallel()
	for i := range 60 {
		h, ref, snap := extFixture(t)
		m := newExtSessions(t, h, &extSource{profile: snap}, nil)
		startExtSession(t, m, ref)
		transport, gen := sessionTransport(m, extKey), sessionState(m, extKey)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = m.stop(t.Context(), extKey)
		}()
		m.markExternalUnavailable(t.Context(), extKey, transport, gen)
		<-done
		if _, err := os.Stat(filepath.Join(m.keysDir(), extKey+".json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("iteration %d: a mark racing a stop recreated the state file: %v", i, err)
		}
	}
	for i := range 60 {
		h, ref, snap := extFixture(t)
		m := newExtSessions(t, h, &extSource{profile: snap}, nil)
		startExtSession(t, m, ref)
		transport, old := sessionTransport(m, extKey), sessionState(m, extKey)
		done := make(chan struct{})
		go func() {
			defer close(done)
			m.restartFresh(t.Context(), extKey)
		}()
		m.markExternalUnavailable(t.Context(), extKey, transport, old)
		<-done
		if state := sessionState(m, extKey); state != nil && state.ExternalUnavailable {
			t.Fatalf("iteration %d: a mark racing a replacement marked the new session", i)
		}
	}
}
