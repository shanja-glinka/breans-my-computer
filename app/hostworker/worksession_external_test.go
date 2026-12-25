package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// extRuntime is the runtime of the external-route tests: a session is alive from its start until its stop, and a test can make
// its agent exit (the shell takes the pane) or its pane vanish. A failing stop leaves the session running, as a real one may.
type extRuntime struct {
	ports.WorkSessionRuntime
	mu      sync.Mutex
	alive   map[string]bool
	shell   map[string]bool
	stopErr error
}

func newExtRuntime() *extRuntime {
	return &extRuntime{alive: map[string]bool{}, shell: map[string]bool{}}
}

func (r *extRuntime) Start(_ context.Context, s ports.WorkSessionSpec) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.alive[s.Key] = true
	return nil
}

func (r *extRuntime) Stop(_ context.Context, key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopErr != nil {
		return r.stopErr
	}
	delete(r.alive, key)
	delete(r.shell, key)
	return nil
}

func (r *extRuntime) List(context.Context) ([]orch.LiveWorkSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []orch.LiveWorkSession
	for key := range r.alive {
		l := orch.LiveWorkSession{Key: key, Alive: true}
		if r.shell[key] {
			l.Phase = orch.WorkPhaseShell
		}
		out = append(out, l)
	}
	return out, nil
}

func (r *extRuntime) setAlive(key string, alive bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if alive {
		r.alive[key] = true
	} else {
		delete(r.alive, key)
	}
}

func (r *extRuntime) setShell(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.shell[key] = true
}

// extSession is the listener of a profile session in the tests. Like the real listener it refuses installs after Close, and
// Close removes its routes.
type extSession struct {
	mu             sync.Mutex
	address, token string
	closed         bool
	closes         int
	closedExternal int
	installs       int
	routes         []string
}

func (s *extSession) Address() string   { return s.address }
func (s *extSession) Token() string     { return s.token }
func (s *extSession) Initialized() bool { return false }

func (s *extSession) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.closes++
	s.routes = nil
	return nil
}

func (s *extSession) CloseExternal() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closedExternal++
	s.routes = nil
}

func (s *extSession) InstallExternal(_ context.Context, servers []ports.ExternalServer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return orch.ErrInvalid
	}
	s.installs++
	s.routes = nil
	for _, e := range servers {
		s.routes = append(s.routes, e.Name)
	}
	return nil
}

// state reads the counters of the listener under its lock.
func (s *extSession) state() (routes []string, closes, closedExternal, installs int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.routes), s.closes, s.closedExternal, s.installs
}

// extTools is the product-tool factory of the tests. A restored listener keeps the address, token and mode it was given.
type extTools struct {
	mu           sync.Mutex
	sessions     []*extSession
	restores     []ports.WorkToolServerOptions
	restoreFails int
}

func (f *extTools) StartWork(_ context.Context, address, token string, _ func(context.Context, producttools.Call) (producttools.Result, error)) (ports.WorkToolSession, error) {
	return &extSession{address: address, token: token}, nil
}

func (f *extTools) StartWorkServers(_ context.Context, o ports.WorkToolServerOptions) (ports.WorkToolRouteSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restores = append(f.restores, o)
	if f.restoreFails > 0 {
		f.restoreFails--
		return nil, errors.New("address in use")
	}
	address, token := o.Address, o.Token
	if address == "" {
		address = "http://127.0.0.1:4577/mcp"
	}
	if token == "" {
		token = strings.Repeat("e", 64)
	}
	s := &extSession{address: address, token: token}
	f.sessions = append(f.sessions, s)
	return s, nil
}

// last is the listener of the most recent profile start or restore.
func (f *extTools) last() *extSession {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessions[len(f.sessions)-1]
}

// calls is the number of listener openings asked of the factory, failed ones included.
func (f *extTools) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.restores)
}

// count is the number of listeners the factory has opened.
func (f *extTools) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sessions)
}

// lastRestore is the options of the most recent listener restore or start.
func (f *extTools) lastRestore() ports.WorkToolServerOptions {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.restores[len(f.restores)-1]
}

// extSource is the snapshot source of the tests: it answers profile, or err, and counts its calls. With gate set, its first call
// closes entered and waits until gate closes or its context ends.
type extSource struct {
	mu      sync.Mutex
	profile ports.WorkSessionProfile
	err     error
	calls   int
	gate    chan struct{}
	entered chan struct{}
}

func (s *extSource) WorkSessionProfile(ctx context.Context, _ string, _ orch.WorkerProfileRef) (ports.WorkSessionProfile, error) {
	s.mu.Lock()
	s.calls++
	first := s.calls == 1
	s.mu.Unlock()
	if first && s.gate != nil {
		close(s.entered)
		select {
		case <-s.gate:
		case <-ctx.Done():
			return ports.WorkSessionProfile{}, ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return ports.WorkSessionProfile{}, s.err
	}
	return s.profile, nil
}

func (s *extSource) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// extHost is one host over a state root: the runtime and the factory survive its restarts, the snapshot source may change.
type extHost struct {
	root    string
	rt      *extRuntime
	tools   *extTools
	backoff time.Duration
}

// newExtSessions is a host process over the state of h, with src as its profile source.
func newExtSessions(t *testing.T, h *extHost, src *extSource, launcher ports.InteractiveLauncher) *WorkSessions {
	t.Helper()
	if launcher == nil {
		launcher = &profileLauncher{}
	}
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: h.rt, Launcher: launcher, Link: nilLink{}, Root: h.root, OwnLogin: true, InputTimeout: time.Minute, QuestionGrace: time.Second,
		Env:        []string{"PATH=/bin"},
		Principals: []ports.PrincipalInfo{{ID: "laptop", AuthMode: "cli_login", Executors: []string{"codex"}}},
		WorkTools:  h.tools, ToolLink: stubToolLink{}, Profiles: src, RouteRecoveryBackoff: h.backoff,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// startExtSession starts the write-mode profile session of the test key and fails the test on a refusal.
func startExtSession(t *testing.T, m *WorkSessions, ref orch.WorkerProfileRef) {
	t.Helper()
	if reason := m.start(t.Context(), "laptop", profileStartArgs("codex", orch.WorkProfileWrite, &ref)); reason != "" {
		t.Fatalf("start refused: %s", reason)
	}
}

// restartExtHost is a new host process over the state of h: it restores the listeners and starts the route recoveries, which the
// caller waits for.
func restartExtHost(t *testing.T, h *extHost, src *extSource) *WorkSessions {
	t.Helper()
	m := newExtSessions(t, h, src, nil)
	m.startupWorkTools(t.Context())
	return m
}

// extFixture is a host with a fresh state root, a profile of the test document and a source that answers it.
func extFixture(t *testing.T) (*extHost, orch.WorkerProfileRef, ports.WorkSessionProfile) {
	t.Helper()
	ref, snap := testWorkerProfile(t, testWorkerDoc())
	h := &extHost{root: t.TempDir(), rt: newExtRuntime(), tools: &extTools{}, backoff: time.Millisecond}
	return h, ref, snap
}

// stopCommand is the Orchestrator's stop of the test key.
func stopCommand(t *testing.T) ports.HostCommand {
	t.Helper()
	raw, err := json.Marshal(ws1.KeyArgs{SessionID: "7b0c1d2e-3f40-4a5b-8c6d-7e8f9a0b1c2d", Key: "a1b2c3d4e5f6a7b8"})
	if err != nil {
		t.Fatal(err)
	}
	return ports.HostCommand{ID: "cmd-stop", Kind: ws1.CommandStop, Args: raw}
}

// TestExternalRoutesEndWithTheirSession: a session that ends through the stop command, the terminal stop or a vanished pane closes
// its listener, and with it every external route; a session whose stop is not proven keeps them, since it may still run.
func TestExternalRoutesEndWithTheirSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, m *WorkSessions, h *extHost)
	}{
		{"stop command", func(t *testing.T, m *WorkSessions, _ *extHost) {
			m.Handle(t.Context(), stopCommand(t), func(ports.HostCommandUpdate) {})
		}},
		{"terminal stop", func(t *testing.T, m *WorkSessions, _ *extHost) {
			if err := m.stop(t.Context(), "a1b2c3d4e5f6a7b8"); err != nil {
				t.Fatal(err)
			}
		}},
		{"vanished pane", func(t *testing.T, m *WorkSessions, h *extHost) {
			h.rt.setAlive("a1b2c3d4e5f6a7b8", false)
			m.launchMu.Lock()
			defer m.launchMu.Unlock()
			m.stopVanishedLocked(t.Context(), "a1b2c3d4e5f6a7b8")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, ref, snap := extFixture(t)
			src := &extSource{profile: snap}
			m := newExtSessions(t, h, src, nil)
			startExtSession(t, m, ref)
			session := h.tools.last()
			if routes, _, _, _ := session.state(); len(routes) != 2 {
				t.Fatalf("the start installed %v, want the two servers", routes)
			}
			tc.end(t, m, h)
			routes, closes, _, _ := session.state()
			if closes != 1 || routes != nil {
				t.Fatalf("after the end: closes=%d routes=%v, want the listener closed and no route", closes, routes)
			}
			if m.key("a1b2c3d4e5f6a7b8") != nil {
				t.Fatal("the ended session is still remembered")
			}
		})
	}
}

// TestExternalRoutesSurviveAnUnprovenStop: the stop of a session that is not proven stopped keeps its listener and routes.
func TestExternalRoutesSurviveAnUnprovenStop(t *testing.T) {
	t.Parallel()
	h, ref, snap := extFixture(t)
	src := &extSource{profile: snap}
	m := newExtSessions(t, h, src, nil)
	startExtSession(t, m, ref)
	h.rt.stopErr = errors.New("unit still running")
	if err := m.stop(t.Context(), "a1b2c3d4e5f6a7b8"); err == nil {
		t.Fatal("an unproven stop reported success")
	}
	if routes, closes, _, _ := h.tools.last().state(); closes != 0 || len(routes) != 2 {
		t.Fatalf("an unproven stop: closes=%d routes=%v, want the session and its routes kept", closes, routes)
	}
}

// TestExternalRoutesEndWhenTheAgentExits: when the agent exits and the shell takes the pane, the routes end while the session is
// kept, and the next start installs its own.
func TestExternalRoutesEndWhenTheAgentExits(t *testing.T) {
	t.Parallel()
	h, ref, snap := extFixture(t)
	m := newExtSessions(t, h, &extSource{profile: snap}, nil)
	startExtSession(t, m, ref)
	h.rt.setShell("a1b2c3d4e5f6a7b8")
	if _, ok := m.reconcileVanishedAsync(t.Context(), m.rememberedKeys()); !ok {
		t.Fatal("the listing of a running shell was not published")
	}
	routes, closes, closedExternal, _ := h.tools.last().state()
	if routes != nil || closedExternal != 1 || closes != 0 {
		t.Fatalf("the agent exited: routes=%v closedExternal=%d closes=%d, want the routes gone and the listener kept", routes, closedExternal, closes)
	}
	if m.key("a1b2c3d4e5f6a7b8") == nil {
		t.Fatal("the shell session was forgotten")
	}
}

// TestExternalRoutesEndWithAFailedStart: a profile start that the launcher refuses leaves no listener and no route behind.
func TestExternalRoutesEndWithAFailedStart(t *testing.T) {
	t.Parallel()
	h, ref, snap := extFixture(t)
	launcher := &profileLauncher{err: errors.New("cli unavailable")}
	m := newExtSessions(t, h, &extSource{profile: snap}, launcher)
	if reason := m.start(t.Context(), "laptop", profileStartArgs("codex", orch.WorkProfileWrite, &ref)); reason != reasonWorkerProfileUnavailable {
		t.Fatalf("the refused start reported %q", reason)
	}
	if routes, closes, _, _ := h.tools.last().state(); closes != 1 || routes != nil {
		t.Fatalf("the refused start: closes=%d routes=%v, want the listener closed", closes, routes)
	}
}

// TestExternalRoutesAreReplacedWithTheSession: a failed resume starts the key anew after its routes closed, so the new session
// installs its own routes and the listener stays on the same address.
func TestExternalRoutesAreReplacedWithTheSession(t *testing.T) {
	t.Parallel()
	h, ref, snap := extFixture(t)
	m := newExtSessions(t, h, &extSource{profile: snap}, nil)
	startExtSession(t, m, ref)
	first := h.tools.last()
	if !m.restartFresh(t.Context(), "a1b2c3d4e5f6a7b8") {
		t.Fatal("the session was not started anew")
	}
	routes, closes, closedExternal, installs := first.state()
	if closedExternal < 1 || installs != 2 || closes != 0 || len(routes) != 2 {
		t.Fatalf("replacement: closedExternal=%d installs=%d closes=%d routes=%v", closedExternal, installs, closes, routes)
	}
}

// TestRestartReinstallsTheRoutesOfALiveProfileSession: a restarted host restores the listener on the address, token and mode the
// session recorded, and installs the routes of the snapshot again without a refusal.
func TestRestartReinstallsTheRoutesOfALiveProfileSession(t *testing.T) {
	t.Parallel()
	h, ref, snap := extFixture(t)
	m := newExtSessions(t, h, &extSource{profile: snap}, nil)
	startExtSession(t, m, ref)
	before := h.tools.last()
	src := &extSource{profile: snap}
	m2 := restartExtHost(t, h, src)
	m2.recoveries.Wait()
	restored := h.tools.lastRestore()
	if restored.Address != before.address || restored.Token != before.token || restored.Mode != orch.WorkProfileWrite {
		t.Fatalf("the listener restored on %q/%q/%q, want the recorded ones", restored.Address, restored.Token, restored.Mode)
	}
	routes, _, _, installs := h.tools.last().state()
	if installs != 1 || !slices.Equal(routes, []string{"docs", "tracker"}) {
		t.Fatalf("the recovery installed %v (%d times), want the write routes once", routes, installs)
	}
	if reason := m2.reason("a1b2c3d4e5f6a7b8"); reason != "" {
		t.Fatalf("a recovered session reports %q", reason)
	}
	if src.count() != 1 {
		t.Fatalf("the recovery read the snapshot %d times, want once", src.count())
	}
}

// TestRecoveryOfAnEndedSessionInstallsNothing: a restored session whose agent is gone is not reinstalled and reads no snapshot.
func TestRecoveryOfAnEndedSessionInstallsNothing(t *testing.T) {
	t.Parallel()
	h, ref, snap := extFixture(t)
	m := newExtSessions(t, h, &extSource{profile: snap}, nil)
	startExtSession(t, m, ref)
	h.rt.setAlive("a1b2c3d4e5f6a7b8", false)
	src := &extSource{profile: snap}
	m2 := restartExtHost(t, h, src)
	m2.recoveries.Wait()
	// The startup sweep removed the state of the key that is gone, so no listener is restored for it.
	if restores := h.tools.count(); restores != 1 {
		t.Fatalf("the ended session got %d listeners, want only the one of its start", restores)
	}
	if src.count() != 0 || m2.reason("a1b2c3d4e5f6a7b8") != "" {
		t.Fatalf("the ended session read %d snapshots and reports %q", src.count(), m2.reason("a1b2c3d4e5f6a7b8"))
	}
}

// TestRecoveryRefusesADigestMismatch: a snapshot whose document does not match the recorded digest is never installed; the session
// is marked external_tools_unavailable at once, and no second attempt is made.
func TestRecoveryRefusesADigestMismatch(t *testing.T) {
	t.Parallel()
	h, ref, snap := extFixture(t)
	m := newExtSessions(t, h, &extSource{profile: snap}, nil)
	startExtSession(t, m, ref)
	changed := snap
	changed.Document = testWorkerDoc()
	changed.Document.Instructions = "A changed profile."
	src := &extSource{profile: changed}
	m2 := restartExtHost(t, h, src)
	m2.recoveries.Wait()
	if routes, closes, _, installs := h.tools.last().state(); installs != 0 || routes != nil || closes != 0 {
		t.Fatalf("a changed profile: installs=%d routes=%v closes=%d, want no route and the listener kept", installs, routes, closes)
	}
	if reason := m2.reason("a1b2c3d4e5f6a7b8"); reason != reasonExternalToolsUnavailable {
		t.Fatalf("the refused snapshot reports %q, want %q", reason, reasonExternalToolsUnavailable)
	}
	if src.count() != 1 {
		t.Fatalf("the refused snapshot was read %d times, want once", src.count())
	}
}

// TestRecoveryGivesUpAfterSixFailuresAndKeepsTheMark: six failed attempts mark the session external_tools_unavailable for the rest
// of its life, the product listener keeps serving, no attempt follows, and a later restart does not try again.
func TestRecoveryGivesUpAfterSixFailuresAndKeepsTheMark(t *testing.T) {
	t.Parallel()
	h, ref, snap := extFixture(t)
	m := newExtSessions(t, h, &extSource{profile: snap}, nil)
	startExtSession(t, m, ref)
	src := &extSource{err: errors.New("orchestrator unreachable")}
	m2 := restartExtHost(t, h, src)
	m2.recoveries.Wait()
	if src.count() != externalRecoveryAttempts {
		t.Fatalf("the recovery made %d attempts, want %d", src.count(), externalRecoveryAttempts)
	}
	if reason := m2.reason("a1b2c3d4e5f6a7b8"); reason != reasonExternalToolsUnavailable {
		t.Fatalf("after six failures the session reports %q", reason)
	}
	if routes, closes, _, installs := h.tools.last().state(); closes != 0 || routes != nil || installs != 0 {
		t.Fatalf("after six failures: closes=%d routes=%v installs=%d, want the listener kept and no route installed", closes, routes, installs)
	}
	m3 := restartExtHost(t, h, src)
	m3.recoveries.Wait()
	if src.count() != externalRecoveryAttempts {
		t.Fatalf("a restart after the mark made more attempts: %d", src.count())
	}
	if reason := m3.reason("a1b2c3d4e5f6a7b8"); reason != reasonExternalToolsUnavailable {
		t.Fatalf("the mark did not survive a restart: %q", reason)
	}
}

// TestRecoveryEndsWithItsContext: a context that ends during the backoff stops the recovery without the mark.
func TestRecoveryEndsWithItsContext(t *testing.T) {
	t.Parallel()
	h, ref, snap := extFixture(t)
	h.backoff = time.Hour
	m := newExtSessions(t, h, &extSource{profile: snap}, nil)
	startExtSession(t, m, ref)
	src := &extSource{err: errors.New("orchestrator unreachable")}
	m2 := newExtSessions(t, h, src, nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m2.startupWorkTools(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for src.count() < 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	m2.recoveries.Wait()
	if src.count() != 1 {
		t.Fatalf("the recovery made %d attempts before its context ended, want one", src.count())
	}
	if reason := m2.reason("a1b2c3d4e5f6a7b8"); reason != "" {
		t.Fatalf("an interrupted recovery reports %q", reason)
	}
}

// TestRecoveryHoldsNeitherLaunchMuNorToolMu: while a recovery waits for its snapshot, a stop of the session proceeds, and the
// recovery installs nothing on the listener the stop closed.
func TestRecoveryHoldsNeitherLaunchMuNorToolMu(t *testing.T) {
	t.Parallel()
	h, ref, snap := extFixture(t)
	m := newExtSessions(t, h, &extSource{profile: snap}, nil)
	startExtSession(t, m, ref)
	gate := make(chan struct{})
	src := &extSource{profile: snap, gate: gate, entered: make(chan struct{})}
	m2 := newExtSessions(t, h, src, nil)
	m2.startupWorkTools(t.Context())
	select {
	case <-src.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the recovery never read the snapshot")
	}
	done := make(chan struct{})
	go func() {
		m2.Handle(t.Context(), stopCommand(t), func(ports.HostCommandUpdate) {})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		close(gate)
		t.Fatal("a stop waited for the route recovery")
	}
	close(gate)
	m2.recoveries.Wait()
	if routes, closes, _, installs := h.tools.last().state(); closes != 1 || routes != nil || installs != 0 {
		t.Fatalf("the stop during recovery: closes=%d routes=%v installs=%d, want the listener closed and no reinstall", closes, routes, installs)
	}
}

// TestRecoveryStopsWhenTheAgentExitsDuringTheFetch: an agent that exits, or a pane that vanishes, while the snapshot is being
// fetched gets no routes: the check under reconcileMu, made after the fetch, refuses the install.
func TestRecoveryStopsWhenTheAgentExitsDuringTheFetch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(rt *extRuntime, key string)
	}{
		{"agent exits", func(rt *extRuntime, key string) { rt.setShell(key) }},
		{"pane vanishes", func(rt *extRuntime, key string) { rt.setAlive(key, false) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, ref, snap := extFixture(t)
			m := newExtSessions(t, h, &extSource{profile: snap}, nil)
			startExtSession(t, m, ref)
			gate := make(chan struct{})
			src := &extSource{profile: snap, gate: gate, entered: make(chan struct{})}
			m2 := newExtSessions(t, h, src, nil)
			m2.startupWorkTools(t.Context())
			select {
			case <-src.entered:
			case <-time.After(5 * time.Second):
				close(gate)
				t.Fatal("the recovery never read the snapshot")
			}
			tc.change(h.rt, "a1b2c3d4e5f6a7b8")
			close(gate)
			m2.recoveries.Wait()
			if routes, closes, _, installs := h.tools.last().state(); installs != 0 || routes != nil || closes != 0 {
				t.Fatalf("the agent left during the fetch: installs=%d routes=%v closes=%d, want no route", installs, routes, closes)
			}
			if reason := m2.reason("a1b2c3d4e5f6a7b8"); reason != "" {
				t.Fatalf("a session whose agent left reports %q", reason)
			}
		})
	}
}

// TestListenerRestoreRetriesWithinTheBudget: a listener that cannot be opened at restart is opened again by the recovery, within
// the same budget, and the routes follow once it is back.
func TestListenerRestoreRetriesWithinTheBudget(t *testing.T) {
	t.Parallel()
	h, ref, snap := extFixture(t)
	m := newExtSessions(t, h, &extSource{profile: snap}, nil)
	startExtSession(t, m, ref)
	h.tools.restoreFails = 2
	m2 := restartExtHost(t, h, &extSource{profile: snap})
	m2.recoveries.Wait()
	if calls := h.tools.calls(); calls != 4 {
		t.Fatalf("listener openings = %d, want the start and three restores", calls)
	}
	if routes, _, _, installs := h.tools.last().state(); installs != 1 || !slices.Equal(routes, []string{"docs", "tracker"}) {
		t.Fatalf("after the listener came back: installs=%d routes=%v, want the write routes once", installs, routes)
	}
	if reason := m2.reason("a1b2c3d4e5f6a7b8"); reason != "" {
		t.Fatalf("a recovered session reports %q", reason)
	}
}

// TestListenerRestoreFailureMarksUnavailable: a listener that never opens uses the whole budget and marks the session
// external_tools_unavailable, persisted; a later restart with the listener back keeps the mark and installs no route.
func TestListenerRestoreFailureMarksUnavailable(t *testing.T) {
	t.Parallel()
	h, ref, snap := extFixture(t)
	m := newExtSessions(t, h, &extSource{profile: snap}, nil)
	startExtSession(t, m, ref)
	h.tools.restoreFails = 100
	src := &extSource{profile: snap}
	m2 := restartExtHost(t, h, src)
	m2.recoveries.Wait()
	if calls := h.tools.calls(); calls != 1+externalRecoveryAttempts {
		t.Fatalf("listener openings = %d, want the start and %d attempts", calls, externalRecoveryAttempts)
	}
	if reason := m2.reason("a1b2c3d4e5f6a7b8"); reason != reasonExternalToolsUnavailable {
		t.Fatalf("a listener that never opened reports %q, want %q", reason, reasonExternalToolsUnavailable)
	}
	if src.count() != 0 {
		t.Fatalf("a session without a listener read the snapshot %d times", src.count())
	}
	h.tools.restoreFails = 0
	m3 := restartExtHost(t, h, src)
	m3.recoveries.Wait()
	if reason := m3.reason("a1b2c3d4e5f6a7b8"); reason != reasonExternalToolsUnavailable {
		t.Fatalf("the mark did not survive a restart: %q", reason)
	}
	if routes, closes, _, installs := h.tools.last().state(); installs != 0 || routes != nil || closes != 0 {
		t.Fatalf("the marked session: installs=%d routes=%v closes=%d, want the listener back and no route", installs, routes, closes)
	}
	if src.count() != 0 {
		t.Fatalf("the marked session read the snapshot %d times", src.count())
	}
}

// TestUnreadableListenerStateMarksUnavailable: a saved listener state that is missing, not JSON or incomplete leaves no listener to
// reopen, so the session is marked external_tools_unavailable at once and the mark is persisted: once the state is valid again, a
// restart keeps the mark, and no listener is opened on a guessed address or snapshot read.
func TestUnreadableListenerStateMarksUnavailable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		content []byte
		remove  bool
	}{
		{"malformed", []byte("not json"), false},
		{"incomplete", []byte(`{"address":"http://127.0.0.1:4577/mcp"}`), false},
		{"missing", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, ref, snap := extFixture(t)
			m := newExtSessions(t, h, &extSource{profile: snap}, nil)
			startExtSession(t, m, ref)
			const key = "a1b2c3d4e5f6a7b8"
			path := m.workToolPath(key)
			valid, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if tc.remove {
				err = os.Remove(path)
			} else {
				err = os.WriteFile(path, tc.content, 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			src := &extSource{profile: snap}
			m2 := restartExtHost(t, h, src)
			m2.recoveries.Wait()
			if reason := m2.reason(key); reason != reasonExternalToolsUnavailable {
				t.Fatalf("an unreadable listener state reports %q, want %q", reason, reasonExternalToolsUnavailable)
			}
			if calls := h.tools.calls(); calls != 1 {
				t.Fatalf("listener openings = %d, want only the start's: no listener may open on an unreadable state", calls)
			}
			if src.count() != 0 {
				t.Fatalf("an unreadable state read the snapshot %d times", src.count())
			}
			if err := os.WriteFile(path, valid, 0o600); err != nil {
				t.Fatal(err)
			}
			m3 := restartExtHost(t, h, src)
			m3.recoveries.Wait()
			if reason := m3.reason(key); reason != reasonExternalToolsUnavailable {
				t.Fatalf("the mark was not persisted: a restart reports %q", reason)
			}
			if routes, _, _, installs := h.tools.last().state(); installs != 0 || routes != nil {
				t.Fatalf("the marked session: installs=%d routes=%v, want no route", installs, routes)
			}
			if src.count() != 0 {
				t.Fatalf("the marked session read the snapshot %d times", src.count())
			}
		})
	}
}
