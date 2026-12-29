package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/providerwire"

	"github.com/google/uuid"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

type workToolTransport struct {
	session    ports.WorkToolSession
	help       ports.ToolSession
	cancel     context.CancelFunc
	configured bool
}
type workToolState struct {
	Address     string `json:"address"`
	Token       string `json:"token"`
	HelpAddress string `json:"helpAddress,omitempty"`
}

func (m *WorkSessions) workToolPath(key string) string {
	return filepath.Join(m.stateDir(), "tool-sessions", key+".json")
}

// configureWorkTools installs explicit launch config without changing native
// workspace/profile/history. Failure retains manual CLI and disables auto input.
// A start with a worker profile (plan not nil) cannot run without its listener and external
// routes (IMPL-059 B8d2b): every failure refuses it with the reason returned, and the caller
// closes the transport it may have opened. The routes are installed before the CLI starts.
func (m *WorkSessions) configureWorkTools(args *ws1.StartArgs, home string, plan *workerPlan) (configured bool, reason string) {
	refuse := func() (bool, string) {
		if plan != nil {
			return false, reasonExternalToolsUnavailable
		}
		return false, ""
	}
	if m.cfg.WorkTools == nil || m.cfg.ToolLink == nil {
		return refuse()
	}
	m.toolMu.Lock()
	defer m.toolMu.Unlock()
	t := m.tools[args.Key]
	if t == nil {
		ctx, cancel := context.WithCancel(context.Background())
		read := func(ctx context.Context, c producttools.Call) (producttools.Result, error) {
			return m.readWorkTool(ctx, args.Key, c)
		}
		var server ports.WorkToolSession
		var e error
		if plan != nil {
			starter, ok := m.cfg.WorkTools.(ports.WorkToolServerStarter)
			if !ok {
				cancel()
				return refuse()
			}
			server, e = starter.StartWorkServers(ctx, ports.WorkToolServerOptions{Mode: args.Profile, Read: read})
		} else {
			server, e = m.cfg.WorkTools.StartWork(ctx, "", "", read)
		}
		if e != nil {
			cancel()
			return refuse()
		}
		t = &workToolTransport{session: server, cancel: cancel}
		m.tools[args.Key] = t
		if e = os.MkdirAll(filepath.Dir(m.workToolPath(args.Key)), 0o700); e == nil {
			if args.HelpOwner && m.cfg.OwnLogin && !args.Computer {
				factory, ok := m.cfg.WorkTools.(ports.ComputerHelpServerFactory)
				if !ok {
					e = producttools.ErrDenied
				} else {
					t.help, e = factory.StartComputerHelpAt(ctx, "", server.Token(), func(c context.Context, call personalv1.HelpCall) (personalv1.HelpRaiseResponse, error) {
						return m.signalComputerHelp(c, args.Key, call)
					})
				}
			}
			if e == nil {
				state := workToolState{Address: server.Address(), Token: server.Token()}
				if t.help != nil {
					state.HelpAddress = t.help.Address()
				}
				e = writeState(m.workToolPath(args.Key), state)
			}
		}
		if e != nil {
			cancel()
			_ = server.Close()
			delete(m.tools, args.Key)
			return refuse()
		}
	}
	if plan != nil {
		routes, ok := t.session.(ports.WorkToolRoutes)
		if !ok {
			return refuse()
		}
		installCtx, cancelInstall := context.WithTimeout(context.Background(), workerInstallTimeout)
		e := routes.InstallExternal(installCtx, plan.external)
		cancelInstall()
		if e != nil {
			return refuse()
		}
	} else if routes, ok := t.session.(ports.WorkToolRoutes); ok {
		// A start without a profile never keeps the external routes of an earlier one on this key.
		routes.CloseExternal()
	}
	args.ProductMCPAddress, args.ProductMCPToken = t.session.Address(), t.session.Token()
	if t.help != nil {
		args.HelpAddress, args.HelpToken = t.help.Address(), t.help.Token()
		args.SystemPrompt += orch.ComputerHelpKnowledge
	}
	if args.Executor == executorClaude && !m.rootDeliversMCP() {
		// A personal session (the owner's own machine) keeps its product file in the home, as before. On a shared host the
		// launcher writes the declaration into the root-written profile folder instead: nothing with the token goes into the
		// agent-writable home (IMPL-059 D18).
		path := filepath.Join(home, ".breans-work-mcp.json")
		// Expose this fixed three-tool catalog without a separate schema search;
		// content reads and native permissions retain their existing admission.
		servers := map[string]any{"breans": map[string]any{"type": "http", "url": t.session.Address(), "alwaysLoad": true, "headers": map[string]string{"Authorization": "Bearer " + t.session.Token()}}}
		if t.help != nil {
			servers["breans_computer"] = map[string]any{"type": "http", "url": t.help.Address(), "alwaysLoad": true, "headers": map[string]string{"Authorization": "Bearer " + t.help.Token()}}
		}
		raw, _ := json.Marshal(map[string]any{"mcpServers": servers})
		// The CLI reads this worker-owned config through its agent group (the group and mode are set on the open descriptor,
		// IMPL-059 B8d2c). The selected session mount hides sibling homes; input admission remains separate.
		if e := writePrivateGroup(path, raw, m.cfg.JournalGroup); e != nil {
			return refuse()
		}
		args.ProductMCPFile = path
	}
	// Configured launch permits first input even if discovery is lazy. Recovery
	// never inherits this evidence: it needs an authenticated initialize request.
	t.configured = true
	return true, ""
}

// rootDeliversMCP reports whether the launcher writes the product declaration of a Claude session into the root-written
// profile folder (IMPL-059 D18): the shared host's isolation does, a personal launcher does not.
func (m *WorkSessions) rootDeliversMCP() bool {
	d, ok := m.cfg.Launcher.(interface{ RootDeliversMCP() bool })
	return ok && d.RootDeliversMCP()
}

// sweepToolLeftovers removes the product-tool key files that no live pane can read: the
// tool-sessions/<key>.json of a start that died between the launch and the pane, and the
// runtime's own <key>.mcp-token payloads. Run calls it at startup, before restoreWorkTools reads
// the files back, and only a successful listing under the configured deadline sweeps: an
// unknown state removes nothing and leaves the sweep pending, which the reconcile tick retries
// ([WorkSessions.retryToolSweep]) until one listing succeeds. It holds launchMu, so a start that
// is just beginning cannot lose the files it is writing.
func (m *WorkSessions) sweepToolLeftovers(ctx context.Context) {
	m.launchMu.Lock()
	defer m.launchMu.Unlock()
	m.sweepToolLeftoversLocked(ctx)
}

// startupWorkTools is the host's startup work on the product-tool key files: the leftover sweep
// and then the restore of the transports of the sessions that survived. Both run in one launchMu
// critical section, which serializes them with every start and stop: a stop either ran before
// (its key file is gone and nothing is reopened) or runs after (it closes what the restore
// opened). It runs beside the terminal link, not in front of it ([WorkSessions.Run]).
func (m *WorkSessions) startupWorkTools(ctx context.Context) {
	m.launchMu.Lock()
	defer m.launchMu.Unlock()
	m.sweepToolLeftoversLocked(ctx)
	m.restoreWorkTools(ctx)
}

// retryToolSweep is the sweep again on a reconcile tick while it is pending. A start or stop that
// holds launchMu is not waited for (the tick must not stall); the next tick tries again.
func (m *WorkSessions) retryToolSweep(ctx context.Context) {
	if !m.launchMu.TryLock() {
		return
	}
	defer m.launchMu.Unlock()
	if m.toolSweepPending.Load() {
		m.sweepToolLeftoversLocked(ctx)
	}
}

// sweepToolLeftoversLocked is the sweep for a caller that holds launchMu. Read, open and remove
// failures are counted and logged once for the sweep; they do not keep it pending, only an
// unknown runtime state does.
func (m *WorkSessions) sweepToolLeftoversLocked(ctx context.Context) {
	live, err := m.listLive(ctx)
	if err != nil {
		m.log.WarnContext(ctx, "tool key files not swept: the runtime cannot be listed; retried on the next tick", event(EventToolKeyFilesNotSwept), slog.Any("error", err))
		return
	}
	m.toolSweepPending.Store(false)
	alive := map[string]bool{}
	for _, s := range live {
		if s.Alive {
			alive[s.Key] = true
		}
	}
	removed, failures := m.sweepKeyFiles(alive)
	if sweeper, ok := m.cfg.Runtime.(ports.ToolTokenSweeper); ok {
		n, e := sweeper.SweepToolTokens(alive)
		if e != nil {
			failures = append(failures, e)
		}
		removed += n
	}
	if len(failures) > 0 {
		m.log.WarnContext(ctx, "tool key files not all swept", event(EventToolKeyFilesSweepFailed), slog.Int("failures", len(failures)), slog.Any("error", errors.Join(failures...)))
	}
	if removed > 0 {
		m.log.InfoContext(ctx, "tool key files of sessions without a live pane removed", event(EventToolKeyFilesRemoved), slog.Int("files", removed))
	}
}

// sweepKeyFiles removes the tool-sessions/<key>.json files (and half-written .tmp ones) of keys
// that are not alive, through a descriptor-rooted directory: a link planted in it cannot redirect
// the removal. A directory that does not exist has no leftovers.
func (m *WorkSessions) sweepKeyFiles(alive map[string]bool) (removed int, failures []error) {
	root, err := os.OpenRoot(filepath.Dir(m.workToolPath("x")))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, []error{err}
	}
	defer func() { _ = root.Close() }()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return 0, []error{err}
	}
	for _, entry := range entries {
		key, ok := strings.CutSuffix(strings.TrimSuffix(entry.Name(), ".tmp"), ".json")
		if !ok || alive[key] {
			continue
		}
		if err := root.Remove(entry.Name()); err != nil {
			failures = append(failures, err)
			continue
		}
		removed++
	}
	return removed, failures
}

// restoreWorkTools reopens the product transports of the sessions that survived a restart. A plain session gets its listener
// back as before. A worker profile session gets its listener back on the recorded address, token and mode, and its external
// routes are installed again in the background from its recorded snapshot (IMPL-059 B8d3). The first listener is opened here,
// under the locks; when it cannot be opened, the recovery opens it again outside them, within the same attempt budget. The routes
// are installed outside launchMu and toolMu. A session whose listener or snapshot cannot come back is marked unavailable. Until
// the routes are back, its external servers answer 404.
func (m *WorkSessions) restoreWorkTools(ctx context.Context) {
	if m.cfg.WorkTools == nil || m.cfg.ToolLink == nil {
		return
	}
	m.mu.Lock()
	keys := make([]keyState, 0, len(m.keys))
	// gens binds each recovery to the state the session has now: a later stop or replacement changes the pointer (IMPL-059 B8d3).
	gens := make(map[string]*keyState, len(m.keys))
	for _, k := range m.keys {
		keys = append(keys, *k)
		gens[k.Key] = k
	}
	m.mu.Unlock()
	var recovering []recoveryStart
	m.toolMu.Lock()
	for _, k := range keys {
		if !k.ProductTools || m.tools[k.Key] != nil {
			continue
		}
		key := k.Key
		state, e := readWorkToolState(m.workToolPath(key))
		if e != nil {
			if k.Profile != nil {
				// Without a readable listener state a profile session has no listener to restore: the recovery records
				// external_tools_unavailable outside the locks, and persists it (IMPL-059 B8d3).
				recovering = append(recovering, recoveryStart{key: key, gen: gens[key], snap: *k.Profile, unreadable: true})
			}
			continue
		}
		if k.Profile == nil {
			toolCtx, cancel := context.WithCancel(context.Background())
			read := func(ctx context.Context, c producttools.Call) (producttools.Result, error) {
				return m.readWorkTool(ctx, key, c)
			}
			server, e := m.cfg.WorkTools.StartWork(toolCtx, state.Address, state.Token, read)
			if e != nil {
				cancel()
				continue
			}
			transport := &workToolTransport{session: server, cancel: cancel}
			if state.HelpAddress != "" && m.cfg.OwnLogin {
				factory, ok := m.cfg.WorkTools.(ports.ComputerHelpServerFactory)
				if !ok {
					cancel()
					_ = server.Close()
					continue
				}
				transport.help, e = factory.StartComputerHelpAt(toolCtx, state.HelpAddress, state.Token, func(c context.Context, call personalv1.HelpCall) (personalv1.HelpRaiseResponse, error) {
					return m.signalComputerHelp(c, key, call)
				})
				if e != nil {
					cancel()
					_ = server.Close()
					continue
				}
			}
			m.tools[key] = transport
			continue
		}
		r := recoveryStart{key: key, state: state, gen: gens[key], snap: *k.Profile, unavailable: k.ExternalUnavailable}
		t, e := m.newRestoredListener(key, state, r.snap)
		if e != nil {
			// The failed listener is the first attempt of the recovery, which opens it again within the same budget (IMPL-059 B8d3).
			r.spent = 1
		} else {
			m.tools[key] = t
			r.transport = t
		}
		recovering = append(recovering, r)
	}
	m.toolMu.Unlock()
	for _, r := range recovering {
		m.startExternalRecovery(ctx, r)
	}
}

func (m *WorkSessions) closeWorkTools() {
	m.toolMu.Lock()
	for key, t := range m.tools {
		t.cancel()
		_ = t.session.Close()
		delete(m.tools, key)
	}
	reads := m.toolReads
	m.toolReads = map[string]*toolReads{}
	m.toolMu.Unlock()
	for _, r := range reads {
		retireWorkReads(r)
	}
}

// retireWorkReads never waits for reads.mu under inputMu. Active calls have a
// 30s context and must finish their current-input gate before draining closes.
func retireWorkReads(r *toolReads) {
	go func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.closed = true
		r.voices.stop()
		r.cache = nil
		if r.resourceRoot != nil {
			_ = r.resourceRoot.Close()
			r.resourceRoot = nil
		}
	}()
}

func (m *WorkSessions) releaseWorkReads(commandID string) {
	m.toolMu.Lock()
	r := m.toolReads[commandID]
	delete(m.toolReads, commandID)
	m.toolMu.Unlock()
	if r != nil {
		retireWorkReads(r)
	}
}

func currentWorkToolScope(in *hostInput) bool {
	ref := in.Args.ToolScope
	return ref != nil && ref.TaskID == in.Args.CommandID && ref.Digest != "" && time.Now().Before(ref.Deadline) &&
		ref.InputBytes == int64(len(in.Args.Text)) && ref.InputBytes+producttools.ToolFramingBytes < producttools.MainReadBytes && utf8.RuneCountInString(in.Args.Text) <= ws1.MaxInputTextRunes
}

func (m *WorkSessions) workToolsReady(in *hostInput) bool {
	if !currentWorkToolScope(in) {
		return false
	}
	k := m.key(in.Args.Key)
	if k == nil || !k.ProductTools {
		return false
	}
	m.toolMu.Lock()
	defer m.toolMu.Unlock()
	t := m.tools[in.Args.Key]
	return t != nil && (t.configured || t.session.Initialized())
}

// currentWorkInput requires the current journal turn and no later manual input.
// Caller holds inputMu, also used by cancellation and terminal FrameInput writes.
func (m *WorkSessions) currentWorkInput(ctx context.Context, key string, c producttools.Call) (*hostInput, error) {
	var in *hostInput
	m.mu.Lock()
	for _, candidate := range m.inputs {
		if candidate.Args.Key == key && candidate.Args.CommandID == c.WorkTaskID && candidate.Args.ToolScope != nil && candidate.Args.ToolScope.Digest == c.WorkScopeDigest {
			in = candidate
			break
		}
	}
	m.mu.Unlock()
	if in == nil || in.Invalidated || terminalInput(in.Status) || in.Status == ws1.InputQueued || !in.canInterrupt || !m.workToolsReady(in) || m.inputContextDirty(in.Args) {
		return nil, producttools.ErrDenied
	}
	invalidated, e := m.inputInvalidated(in.Args)
	if e != nil || invalidated {
		return nil, producttools.ErrDenied
	}
	m.follow(ctx, in)
	m.mu.Lock()
	manual := m.keyed[key]
	m.mu.Unlock()
	if terminalInput(in.Status) || in.TurnID == "" || in.tracker == nil || manual.After(in.Typed) {
		return nil, producttools.ErrDenied
	}
	turns := in.tracker.Turns()
	if len(turns) == 0 {
		return nil, producttools.ErrDenied
	}
	last := turns[len(turns)-1]
	if last.ID != in.TurnID || last.Done || !sameMessage(last.User, in.Args.Text) {
		return nil, producttools.ErrDenied
	}
	return in, nil
}

// workToolReceipt persists and acknowledges enforcement evidence before content
// disclosure. A local journal alone is not the Orchestrator's native turn proof.
func (m *WorkSessions) prepareWorkToolReceipt(in *hostInput) ([]byte, error) {
	if m.cfg.Reports == nil {
		return nil, producttools.ErrDenied
	}
	if e := m.persistInput(in); e != nil {
		return nil, e
	}
	out := ws1.InputResult{Status: in.Status, NativeID: m.nativeID(in.Args.Key), NativeTurnID: in.TurnID, ScopeDigest: in.Args.ToolScope.Digest, ToolTraces: providerwire.ToolTraces(in.ToolTraces)}
	return json.Marshal(out)
}

func (m *WorkSessions) sendWorkToolReceipt(ctx context.Context, commandID string, raw []byte) error {
	return m.cfg.Reports.UpdateCommand(ctx, commandID, ports.HostCommandUpdate{State: ports.CommandRunning, Result: raw})
}

func (m *WorkSessions) readWorkTool(ctx context.Context, key string, c producttools.Call) (out producttools.Result, err error) {
	// A tool call is accepted work until it returns: a personal update waits for it (IMPL-059 B15c). It belongs to the turn
	// whose message is pending, so it is admitted while that message holds the gate.
	ticket, gerr := m.cfg.Gate.Continue("tool")
	if gerr != nil {
		return out, producttools.ErrDenied
	}
	defer ticket.Leave()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// Journal write and MCP call can race by milliseconds. Poll only this known
	// input, without granting rights before its exact native user turn appears.
	for range 10 {
		m.inputMu.Lock()
		_, err = m.currentWorkInput(ctx, key, c)
		m.inputMu.Unlock()
		if err == nil {
			break
		}
		if !sleep(ctx, 100*time.Millisecond) {
			return out, producttools.ErrDenied
		}
	}
	if err != nil {
		return out, err
	}
	m.inputMu.Lock()
	in, err := m.currentWorkInput(ctx, key, c)
	if err != nil {
		m.inputMu.Unlock()
		return out, err
	}
	m.toolMu.Lock()
	if m.tools[key] == nil {
		m.toolMu.Unlock()
		m.inputMu.Unlock()
		return out, producttools.ErrDenied
	}
	reads := m.toolReads[in.CommandID]
	if reads == nil {
		k := m.key(key)
		if k == nil || uuid.Validate(in.Args.CommandID) != nil {
			m.toolMu.Unlock()
			m.inputMu.Unlock()
			return out, producttools.ErrDenied
		}
		dir := filepath.Join(k.Dir, ".breans-resources", in.Args.CommandID)
		// OpenRoot prevents parent symlinks from escaping the existing workspace.
		root, e := os.OpenRoot(k.Dir)
		resourceRoot := root
		relative := filepath.Join(".breans-resources", in.Args.CommandID)
		if e == nil {
			e = root.MkdirAll(relative, 0o750)
		}
		if e != nil {
			if resourceRoot != nil {
				_ = resourceRoot.Close()
			}
			m.toolMu.Unlock()
			m.inputMu.Unlock()
			return out, e
		}
		// Directory descriptors avoid following a concurrent model-planted link.
		file, e := resourceRoot.Open(relative)
		if e == nil && m.cfg.JournalGroup > 0 {
			e = file.Chown(-1, m.cfg.JournalGroup)
			if e == nil {
				e = file.Chmod(os.ModeSetgid | 0o750)
			}
		}
		if file != nil {
			_ = file.Close()
		}
		if e != nil {
			_ = resourceRoot.Close()
			m.toolMu.Unlock()
			m.inputMu.Unlock()
			return out, e
		}
		remaining := producttools.MainReadBytes - in.Args.ToolScope.InputBytes - producttools.ToolFramingBytes
		reads = &toolReads{speech: m.cfg.Speech, turn: context.WithoutCancel(ctx), workKey: key, workdir: dir, resourceRoot: resourceRoot, resourcePrefix: relative, nativeAllowed: true, remaining: remaining, cache: map[string]cachedToolResult{}}
		reads.invoke = func(ctx context.Context, call producttools.Call) (producttools.Result, error) {
			m.inputMu.Lock()
			active, e := m.currentWorkInput(ctx, key, call)
			var raw []byte
			turn := ""
			if e == nil {
				raw, e = m.prepareWorkToolReceipt(active)
				turn = active.TurnID
			}
			m.inputMu.Unlock()
			if e != nil {
				return producttools.Result{}, e
			}
			// Remote progress acknowledgement and selected downloads never hold inputMu.
			if e := m.sendWorkToolReceipt(ctx, active.CommandID, raw); e != nil {
				return producttools.Result{}, e
			}
			m.inputMu.Lock()
			_, e = m.currentWorkInput(ctx, key, call)
			m.inputMu.Unlock()
			if e != nil {
				return producttools.Result{}, e
			}
			result, e := m.cfg.ToolLink.ProductWorkTool(ctx, producttools.WorkQuery{SessionID: active.Args.SessionID, HostCommandID: active.CommandID, TaskID: active.Args.CommandID, NativeTurnID: turn, ScopeDigest: active.Args.ToolScope.Digest, Call: call})
			if e != nil {
				return producttools.Result{}, e
			}
			m.inputMu.Lock()
			_, e = m.currentWorkInput(ctx, key, call)
			m.inputMu.Unlock()
			if e != nil {
				return producttools.Result{}, e
			}
			return result, nil
		}
		reads.trace = func(ctx context.Context, t toolTrace) error {
			m.inputMu.Lock()
			active, e := m.currentWorkInput(ctx, key, t.Call)
			if e != nil {
				if t.Status == "failed" && in.Args.CommandID == t.Call.WorkTaskID && in.Args.ToolScope.Digest == t.Call.WorkScopeDigest && len(in.ToolTraces) < producttools.MaxCalls*3 {
					in.ToolTraces = append(in.ToolTraces, t)
					e = m.persistFailedToolTrace(in)
				}
				m.inputMu.Unlock()
				return e
			}
			if len(active.ToolTraces) >= producttools.MaxCalls*3 {
				m.inputMu.Unlock()
				return producttools.ErrBudget
			}
			active.ToolTraces = append(active.ToolTraces, t)
			active.ToolRemaining = reads.remaining
			active.Reported = ""
			raw, e := m.prepareWorkToolReceipt(active)
			id := active.CommandID
			m.inputMu.Unlock()
			if e != nil {
				return e
			}
			return m.sendWorkToolReceipt(ctx, id, raw)
		}
		m.toolReads[in.CommandID] = reads
	}
	m.toolMu.Unlock()
	m.inputMu.Unlock()
	out, err = reads.read(ctx, c)
	if err != nil {
		return producttools.Result{}, err
	}
	// This final gate also covers cached results: metadata admission and receipt
	// cannot authorize bytes after manual/cancel/dirty/terminal interference.
	m.inputMu.Lock()
	_, err = m.currentWorkInput(ctx, key, c)
	m.inputMu.Unlock()
	if err != nil {
		reads.mu.Lock()
		_ = reads.sendTrace(ctx, toolTrace{Type: "product_tool_result", Call: c, Status: "failed"})
		reads.mu.Unlock()
		return producttools.Result{}, err
	}
	return out, nil
}

func (m *WorkSessions) closeWorkTool(key string) {
	m.toolMu.Lock()
	if t := m.tools[key]; t != nil {
		t.cancel()
		_ = t.session.Close()
		delete(m.tools, key)
	}
	retired := []*toolReads{}
	for id, r := range m.toolReads {
		if r.workKey == key {
			retired = append(retired, r)
			delete(m.toolReads, id)
		}
	}
	m.toolMu.Unlock()
	for _, r := range retired {
		retireWorkReads(r)
	}
	_ = os.Remove(m.workToolPath(key))
}

// persistFailedToolTrace never resurrects an acknowledged terminal hostInput.
// A late failure keeps a compact private receipt, with no native text or token.
func (m *WorkSessions) persistFailedToolTrace(in *hostInput) error {
	if !terminalInput(in.Status) || in.Reported != in.Status {
		return m.persistInput(in)
	}
	path := filepath.Join(m.stateDir(), "tool-receipts", in.CommandID+".json")
	if e := os.MkdirAll(filepath.Dir(path), 0o700); e != nil {
		return e
	}
	return writeState(path, struct {
		HostCommandID string               `json:"hostCommandId"`
		TaskID        string               `json:"taskId"`
		NativeTurnID  string               `json:"nativeTurnId"`
		ScopeDigest   string               `json:"scopeDigest"`
		Traces        []producttools.Trace `json:"toolTraces"`
	}{in.CommandID, in.Args.CommandID, in.TurnID, in.Args.ToolScope.Digest, in.ToolTraces})
}
