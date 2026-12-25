package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// External routes of a worker profile session: lifecycle and restart recovery (IMPL-059 B8d3). The routes of a session live
// on its listener and never outlive its agent. They end with the session (a stop, a kill, a removal, a transfer away: all stop
// the session through [WorkSessions.stopLocked], which closes the listener), when the agent exits (the shell takes the pane),
// and with a replacement (a failed resume closes the routes before the key starts anew). When the agent of a session runs
// again in its pane, its routes are installed again from the recorded snapshot, as a restart does.
//
// After a host restart the listener of a profile session is restored on its recorded address, token and mode, and its routes
// are installed again in the background, outside launchMu and toolMu, from the snapshot the session recorded. The listener and
// the routes share one budget of externalRecoveryAttempts attempts; when it is spent, the session is marked
// external_tools_unavailable for the rest of its life. The mark belongs to the state of the session it was taken for: a stop
// or a replacement that happens meanwhile is never written over.

// externalRecoveryAttempts bounds the attempts to restore the listener and the external routes of a restored profile session.
const externalRecoveryAttempts = 6

// externalRecoveryMaxWait caps the wait between two attempts; the first wait is WorkSessionsConfig.RouteRecoveryBackoff.
const externalRecoveryMaxWait = 30 * time.Second

// defaultRouteRecoveryBackoff is the first wait between two attempts when none is configured.
const defaultRouteRecoveryBackoff = 2 * time.Second

// workerSnapshot is the worker profile snapshot a session started with, kept in the session's state: its reference, the
// session id the Orchestrator fetches it by and the access mode. It holds no value; restart recovery reads the document again
// from it, and a document that no longer matches the digest is never installed.
type workerSnapshot struct {
	SessionID string `json:"sessionId"`
	ID        string `json:"id"`
	Version   int64  `json:"version"`
	Digest    string `json:"digest"`
	Mode      string `json:"mode"`
}

// ref is the profile reference of the snapshot.
func (s workerSnapshot) ref() orch.WorkerProfileRef {
	return orch.WorkerProfileRef{ID: s.ID, Version: s.Version, Digest: s.Digest}
}

// snapshotOf records the snapshot of a start that installed external routes; nil for a start without them.
func snapshotOf(args ws1.StartArgs, plan *workerPlan) *workerSnapshot {
	if plan == nil || len(plan.external) == 0 || args.WorkerProfile == nil {
		return nil
	}
	return &workerSnapshot{SessionID: args.SessionID, ID: args.WorkerProfile.ID, Version: args.WorkerProfile.Version, Digest: args.WorkerProfile.Digest, Mode: args.Profile}
}

// recoveryStart is one profile session whose listener or external routes come back in the background. transport is nil while
// the listener is still to be opened; gen is the state of the session the recovery serves; spent counts the attempts restoreWorkTools
// already made on it.
type recoveryStart struct {
	key         string
	state       workToolState
	transport   *workToolTransport
	gen         *keyState
	snap        workerSnapshot
	unavailable bool
	// unreadable is set when the saved listener state cannot be read: there is no listener to reopen.
	unreadable bool
	spent      int
}

// readWorkToolState reads the saved listener state of a session. A file that cannot be read, is not JSON, or lacks the address or
// the token is an error: such a state would open a listener on a new address the CLI does not know.
func readWorkToolState(path string) (workToolState, error) {
	var state workToolState
	raw, err := os.ReadFile(path) //nolint:gosec // this host's own state directory
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return workToolState{}, err
	}
	if state.Address == "" || state.Token == "" {
		return workToolState{}, errors.New("listener state incomplete")
	}
	return state, nil
}

// recoveryResult is the outcome of one attempt of a restored session.
type recoveryResult int

const (
	// recoveryRestored: the listener is open and the routes are installed from the snapshot.
	recoveryRestored recoveryResult = iota
	// recoveryRetry: the attempt failed, or waits for a start, restart or stop in progress; another attempt follows.
	recoveryRetry
	// recoveryRefused: the snapshot cannot be installed (another digest, a document or a secret that does not check); no
	// further attempt would read another answer.
	recoveryRefused
	// recoveryEnded: the session ended, or its agent exited: nothing is installed and nothing is marked.
	recoveryEnded
)

// startExternalRecovery runs the recovery of one profile session in the background. The goroutine takes neither launchMu nor
// toolMu for the fetch, and reconcileMu only for the moment it installs routes. Run waits for it before the transports are closed.
// It starts nothing and returns false while another recovery of the same key runs.
func (m *WorkSessions) startExternalRecovery(ctx context.Context, r recoveryStart) bool {
	m.mu.Lock()
	if m.recovering[r.key] {
		m.mu.Unlock()
		return false
	}
	m.recovering[r.key] = true
	m.mu.Unlock()
	m.recoveries.Go(func() {
		defer m.endRecovery(r.key)
		m.recoverExternalRoutes(ctx, r)
	})
	return true
}

// endRecovery records that the recovery of key has ended.
func (m *WorkSessions) endRecovery(key string) {
	m.mu.Lock()
	delete(m.recovering, key)
	m.mu.Unlock()
}

// recoverExternalRoutes makes the attempts of r, up to externalRecoveryAttempts in all, with a bounded backoff between them. It
// stops when the session is no longer the one it serves (ended or replaced), when ctx ends (a shutdown never marks a session), or
// when the routes are installed. Once the attempts are spent, or an attempt refuses the snapshot, the session is marked unavailable.
func (m *WorkSessions) recoverExternalRoutes(ctx context.Context, r recoveryStart) {
	for attempts := r.spent; ; {
		// Cancellation is checked before the budget: the last attempt of a stopped host never marks the session.
		if ctx.Err() != nil || !m.current(r.key, r.transport, r.gen) {
			return
		}
		if attempts >= externalRecoveryAttempts {
			m.markExternalUnavailable(ctx, r.key, r.transport, r.gen)
			return
		}
		if attempts > 0 && !sleep(ctx, m.recoveryWait(attempts)) {
			return
		}
		attempts++
		switch m.attemptRecovery(ctx, &r) {
		case recoveryRestored:
			m.log.InfoContext(ctx, "work session external routes restored", slog.String("session", r.key))
			return
		case recoveryEnded:
			return
		case recoveryRefused:
			m.markExternalUnavailable(ctx, r.key, r.transport, r.gen)
			return
		case recoveryRetry:
			m.log.WarnContext(ctx, "work session external routes not restored yet; retrying", slog.String("session", r.key), slog.Int("attempt", attempts))
		}
	}
}

// attemptRecovery is one attempt: the listener is opened when it is still missing, and then the routes are installed. An
// unavailable session needs only its listener back, so its routes are not installed again. A session whose listener state cannot
// be read has nothing to reopen: it is refused when its agent runs, and left to reconciliation when it has ended.
func (m *WorkSessions) attemptRecovery(ctx context.Context, r *recoveryStart) recoveryResult {
	if r.unreadable {
		if res := m.agentRunning(ctx, *r); res != recoveryRestored {
			return res
		}
		return recoveryRefused
	}
	if r.transport == nil {
		t, err := m.openRestoredListener(ctx, *r)
		if err != nil {
			m.log.WarnContext(ctx, "work session listener not restored", slog.String("session", r.key), slog.Any("error", err))
			return recoveryRetry
		}
		if t == nil {
			return recoveryEnded
		}
		r.transport = t
	}
	if r.unavailable {
		return recoveryRefused
	}
	return m.installRecovered(ctx, *r)
}

// openRestoredListener opens the listener of a restored session outside the locks and keeps it only while the session is still
// the one of r and has no listener. It returns nil and no error when the session ended or was replaced meanwhile.
func (m *WorkSessions) openRestoredListener(ctx context.Context, r recoveryStart) (*workToolTransport, error) {
	t, err := m.newRestoredListener(r.key, r.state, r.snap)
	if err != nil {
		return nil, err
	}
	m.toolMu.Lock()
	m.mu.Lock()
	kept := ctx.Err() == nil && m.tools[r.key] == nil && m.keys[r.key] == r.gen
	if kept {
		m.tools[r.key] = t
	}
	m.mu.Unlock()
	m.toolMu.Unlock()
	if !kept {
		t.cancel()
		_ = t.session.Close()
		return nil, nil
	}
	return t, nil
}

// newRestoredListener starts the listener of a restored profile session on the address, token and mode it recorded. Its product
// catalogue is served as before; its routes are installed by the recovery.
func (m *WorkSessions) newRestoredListener(key string, state workToolState, snap workerSnapshot) (*workToolTransport, error) {
	read := func(ctx context.Context, c producttools.Call) (producttools.Result, error) {
		return m.readWorkTool(ctx, key, c)
	}
	toolCtx, cancel := context.WithCancel(context.Background())
	server, err := m.restoreWorkRoutes(toolCtx, state, snap, read)
	if err != nil {
		cancel()
		return nil, err
	}
	transport := &workToolTransport{session: server, cancel: cancel}
	if state.HelpAddress != "" && m.cfg.OwnLogin {
		factory, ok := m.cfg.WorkTools.(ports.ComputerHelpServerFactory)
		if !ok {
			cancel()
			_ = server.Close()
			return nil, producttools.ErrDenied
		}
		transport.help, err = factory.StartComputerHelpAt(toolCtx, state.HelpAddress, state.Token, func(ctx context.Context, call personalv1.HelpCall) (personalv1.HelpRaiseResponse, error) {
			return m.signalComputerHelp(ctx, key, call)
		})
		if err != nil {
			cancel()
			_ = server.Close()
			return nil, err
		}
	}
	return transport, nil
}

// installRecovered installs the routes of a session whose listener is open. The snapshot is fetched and checked against its
// digest without any lock; then, under reconcileMu, the session is checked again and its routes are installed. Reconciliation
// closes the routes of a session under reconcileMu, so an agent that exits during the fetch cannot be given routes afterwards.
func (m *WorkSessions) installRecovered(ctx context.Context, r recoveryStart) recoveryResult {
	if res := m.agentRunning(ctx, r); res != recoveryRestored {
		return res
	}
	plan, permanent, err := m.fetchWorkerPlan(ctx, r.snap.SessionID, r.snap.ref(), r.snap.Mode)
	if err != nil {
		m.log.WarnContext(ctx, "work session worker profile not read for its routes", slog.String("session", r.key), slog.Any("error", err))
		if permanent {
			return recoveryRefused
		}
		return recoveryRetry
	}
	if plan == nil {
		return recoveryRefused
	}
	routes, ok := r.transport.session.(ports.WorkToolRoutes)
	if !ok {
		return recoveryRefused
	}
	installCtx, cancel := context.WithTimeout(ctx, workerInstallTimeout)
	defer cancel()
	m.reconcileMu.Lock()
	defer m.reconcileMu.Unlock()
	if res := m.agentRunningLocked(ctx, r); res != recoveryRestored {
		return res
	}
	if err := routes.InstallExternal(installCtx, plan.external); err != nil {
		m.log.WarnContext(ctx, "work session external routes not installed", slog.String("session", r.key), slog.Any("error", err))
		return recoveryRetry
	}
	return recoveryRestored
}

// agentRunning is [WorkSessions.agentRunningLocked] under reconcileMu, for a check before the snapshot is fetched.
func (m *WorkSessions) agentRunning(ctx context.Context, r recoveryStart) recoveryResult {
	m.reconcileMu.Lock()
	defer m.reconcileMu.Unlock()
	return m.agentRunningLocked(ctx, r)
}

// agentRunningLocked reports whether the session of r still runs its agent and is still the one r serves. A shell (the agent
// exited) ends its routes. A start, restart or stop in progress is a wait, not an end: its outcome decides the next attempt. The
// caller holds reconcileMu, under which reconciliation closes routes, so the answer holds for the install that follows it.
func (m *WorkSessions) agentRunningLocked(ctx context.Context, r recoveryStart) recoveryResult {
	live, err := m.listLive(ctx)
	if err != nil {
		return recoveryRetry
	}
	listed := slices.IndexFunc(live, func(l orch.LiveWorkSession) bool { return l.Key == r.key })
	if listed < 0 || !live[listed].Alive {
		return recoveryEnded
	}
	if live[listed].Phase == orch.WorkPhaseShell {
		m.endAgentRoutes(r.key)
		return recoveryEnded
	}
	if !m.current(r.key, r.transport, r.gen) {
		return recoveryEnded
	}
	if m.busySnapshot()[r.key] {
		return recoveryRetry
	}
	return recoveryRestored
}

// endAgentRoutes closes the external routes of key because its agent exited, and records that they must come back when the agent
// runs again (IMPL-059 B8d3). The caller holds reconcileMu.
func (m *WorkSessions) endAgentRoutes(key string) {
	m.mu.Lock()
	m.agentEnded[key] = true
	m.mu.Unlock()
	m.closeWorkExternal(key)
}

// resumeAgentRoutes installs again the routes of key once its agent runs again in the pane, when they were closed because the
// agent had exited. It takes the same path as a restart: the snapshot is read again and validated, and the recovery runs in the
// background. The caller holds reconcileMu; the flag stays set while a recovery of the key runs, so the next pass retries it.
func (m *WorkSessions) resumeAgentRoutes(ctx context.Context, key string) {
	m.toolMu.Lock()
	m.mu.Lock()
	t, gen, life := m.tools[key], m.keys[key], m.life
	resume := t != nil && gen != nil && m.agentEnded[key] && gen.Profile != nil && !gen.ExternalUnavailable
	var snap workerSnapshot
	if resume {
		snap = *gen.Profile
	}
	m.mu.Unlock()
	m.toolMu.Unlock()
	if !resume {
		return
	}
	// The recovery runs on the lifetime context of the host: the caller's context may be a report that a dropped terminal link cancels.
	if life == nil {
		life = ctx
	}
	if m.startExternalRecovery(life, recoveryStart{key: key, transport: t, gen: gen, snap: snap}) {
		m.mu.Lock()
		delete(m.agentEnded, key)
		m.mu.Unlock()
	}
}

// recoveryWait is the wait after the given failed attempt: the configured first wait, doubled for each later attempt and
// capped at externalRecoveryMaxWait.
func (m *WorkSessions) recoveryWait(attempt int) time.Duration {
	d := m.cfg.RouteRecoveryBackoff
	for i := 1; i < attempt && d < externalRecoveryMaxWait; i++ {
		d *= 2
	}
	return min(d, externalRecoveryMaxWait)
}

// markExternalUnavailable marks the session that t and gen describe external_tools_unavailable for the rest of its life. The
// transport check, the state check and the write of the state happen under toolMu and mu together, so a stop or a replacement
// that removes the session first leaves no file behind, and one that runs after keeps the mark in the file it removes. A nil t
// stands for a session whose listener could not be opened. The mark is reported with the live session (see [WorkSessions.reason]).
func (m *WorkSessions) markExternalUnavailable(ctx context.Context, key string, t *workToolTransport, gen *keyState) {
	if ctx.Err() != nil {
		return
	}
	m.stateMu.Lock()
	m.toolMu.Lock()
	m.mu.Lock()
	marked := gen != nil && m.tools[key] == t && m.keys[key] == gen
	if marked {
		gen.ExternalUnavailable = true
		state := *gen
		if err := writeState(filepath.Join(m.keysDir(), key+".json"), &state); err != nil {
			m.log.WarnContext(ctx, "work session unavailable mark not saved", slog.String("session", key), slog.Any("error", err))
		}
	}
	m.mu.Unlock()
	m.toolMu.Unlock()
	m.stateMu.Unlock()
	if !marked {
		return
	}
	m.log.WarnContext(ctx, "work session external tools unavailable", slog.String("session", key), slog.String("reason", reasonExternalToolsUnavailable))
	m.report(ctx)
}

// externalMarked reports whether the session of key is marked external_tools_unavailable.
func (m *WorkSessions) externalMarked(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := m.keys[key]
	return k != nil && k.ExternalUnavailable
}

// closeWorkExternal removes every external route of the listener of key and keeps the listener and the product catalogue. The
// caller holds nothing but reconcileMu or no lock; it never holds mu.
func (m *WorkSessions) closeWorkExternal(key string) {
	m.toolMu.Lock()
	defer m.toolMu.Unlock()
	t := m.tools[key]
	if t == nil {
		return
	}
	if routes, ok := t.session.(ports.WorkToolRoutes); ok {
		routes.CloseExternal()
	}
}

// current reports whether t is still the listener of key and gen is still the state of the session of key. A nil t stands for a
// session whose listener is still to be opened. Both are read under toolMu and mu together.
func (m *WorkSessions) current(key string, t *workToolTransport, gen *keyState) bool {
	m.toolMu.Lock()
	defer m.toolMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tools[key] == t && m.keys[key] == gen
}

// restoreWorkRoutes reopens the listener of a profile session on the address, token and mode it recorded, without routes; the
// routes are installed afterwards by the recovery. The product catalogue is served as before.
func (m *WorkSessions) restoreWorkRoutes(ctx context.Context, state workToolState, snap workerSnapshot, read func(context.Context, producttools.Call) (producttools.Result, error)) (ports.WorkToolSession, error) {
	starter, ok := m.cfg.WorkTools.(ports.WorkToolServerStarter)
	if !ok {
		return nil, errors.New("tool factory cannot restore a worker listener")
	}
	s, err := starter.StartWorkServers(ctx, ports.WorkToolServerOptions{Address: state.Address, Token: state.Token, Mode: snap.Mode, Read: read})
	if err != nil {
		return nil, err
	}
	return s, nil
}
