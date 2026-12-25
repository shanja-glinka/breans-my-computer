package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// ShellSupport is what a computer needs to run the terminal of a work (IMPL-071 Z5). A nil value announces nothing and refuses the
// command.
type ShellSupport struct {
	// Host holds the work core's folder source and rules; the terminal uses the folder of the work the core binds, never a path of the command.
	Host *WorkHost
	// Launcher builds the pane command: the owner's login shell in a clean environment.
	Launcher ports.WorkShellLauncher
	// Verified reports whether the probe of the terminal passed on this computer. It is asked before every start.
	Verified func(ctx context.Context) bool
	// Interval is how often the folder generation of the live shells is read (default 5s).
	Interval time.Duration
	// Gate takes the folder from the work core before a shell starts and settles the reserve (IMPL-071, D-143). Nil keeps the terminal as it was.
	Gate ShellGate
}

// Shell refusal codes of the host (the command's failure reasons).
const (
	reasonShellCapability = "capability_missing"
	reasonShellWorkspace  = "workspace_unavailable"
	reasonShellGeneration = ws1.ReasonGenerationChanged
	reasonShellStart      = "start_failed"
)

// shellState is what the computer keeps of one live shell: its work and the folder generation it started under. It is stored beside
// the session tree, so a restarted program checks the shell against the binding as it is then.
type shellState struct {
	Kind string `json:"kind,omitempty"`
	// ConversationID is the conversation the terminal was opened from (IMPL-125).
	ConversationID string `json:"conversationId,omitempty"`
	Key            string `json:"key"`
	SessionID      string `json:"sessionId"`
	WorkID         string `json:"workId"`
	// ContainerID is the container of the work in the core: the folder is resolved by it, not by the work id.
	ContainerID string `json:"containerId"`
	Generation  int64  `json:"generation"`
}

func (m *WorkSessions) shellDir(key string) string { return filepath.Join(m.cfg.Root, "shells", key) }

// startShell starts the terminal of a work: the owner's own login shell in the folder, no sandbox and returns a safe reason code on refusal. The folder comes from this computer's
// own binding of the work; the generation of that binding is read before the pane is created and again right after, and the command's
// generation, when it names one, must be the current one. A difference stops the pane at once.
func (m *WorkSessions) startShell(ctx context.Context, args ws1.ShellStartArgs) string {
	if args.Kind == ws1.KindComputer {
		return m.startComputerShell(ctx, args)
	}
	if args.Kind != "" && args.Kind != ws1.KindShell {
		return "invalid_args"
	}
	sup := m.cfg.Shells
	if !orch.ValidWorkKey(args.Key) || args.SessionID == "" || args.WorkID == "" || args.ContainerID == "" {
		return "invalid_args"
	}
	if reason := m.consent(args.ConversationID); reason != "" {
		return reason
	}
	if sup == nil || sup.Host == nil || sup.Host.Source == nil || sup.Launcher == nil || sup.Verified == nil || !sup.Verified(ctx) {
		return reasonShellCapability
	}
	m.launchMu.Lock()
	defer m.launchMu.Unlock()
	defer m.beginKey(args.Key)()
	live, err := m.listLive(ctx)
	if err != nil {
		return reasonShellStart
	}
	for _, session := range live {
		if session.Key == args.Key && session.Alive {
			return ""
		}
	}
	// Asked again under the lock: an access taken away meanwhile opens no pane.
	if reason := m.consent(args.ConversationID); reason != "" {
		return reason
	}
	ref, err := sup.Host.Source.Workspace(ctx, args.ContainerID)
	if err != nil || ref.RealPath == "" || ref.Mode == workbridgev1.WorkspaceNone {
		return reasonShellWorkspace
	}
	if args.FolderGeneration != 0 && ref.Generation != args.FolderGeneration {
		return reasonShellGeneration
	}
	resolved, err := sup.Host.Rules.Check(ref.RealPath)
	if err != nil {
		m.log.WarnContext(ctx, "work shell folder refused", slog.String("session", args.SessionID), slog.Any("error", err))
		return reasonShellWorkspace
	}
	pin, err := pinFolder(resolved)
	if err != nil {
		return reasonShellWorkspace
	}
	defer pin.Close()
	argv, err := sup.Launcher.ShellArgv(args.SessionID)
	if err != nil {
		return reasonShellCapability
	}
	reserved := false
	if gate := m.gate(); gate != nil {
		// The folder is taken from the work core before anything is created (D-143): the answer is a grant, or the shell does not start.
		callCtx, cancel := context.WithTimeout(ctx, gateTimeout)
		grant, err := gate.Reserve(callCtx, args.ContainerID, args.SessionID, args.SessionID, args.Key)
		cancel()
		if err != nil {
			return reasonShellStart
		}
		if !grant.Granted {
			return reasonShellWorkspace
		}
		reserved = true
		if err := m.writeIntent(shellIntent{ReserveID: args.SessionID, ContainerID: args.ContainerID, Key: args.Key, AtUnix: time.Now().Unix()}); err != nil {
			m.settleGate(ctx, args.ContainerID, args.SessionID, shellCancelled)
			return reasonShellStart
		}
		// A withdrawal seen before the session is created ends the start: no session is made.
		if state, err := gate.State(ctx, args.ContainerID, args.SessionID); err != nil || state != shellReserved {
			m.cancelStart(ctx, args)
			return reasonShellGeneration
		}
	}
	if err := m.writeShellState(shellState{Key: args.Key, ConversationID: args.ConversationID, SessionID: args.SessionID, WorkID: args.WorkID, ContainerID: args.ContainerID, Generation: ref.Generation}); err != nil {
		m.cancelStartIf(ctx, reserved, args)
		return reasonShellStart
	}
	if err := m.cfg.Runtime.Start(ctx, ports.WorkSessionSpec{Key: args.Key, Dir: resolved, Argv: argv, Cols: m.cfg.Cols, Rows: m.cfg.Rows}); err != nil {
		if errors.Is(err, ports.ErrWorkSessionExists) {
			return ""
		}
		m.log.WarnContext(ctx, "work shell start failed", slog.String("session", args.SessionID), slog.Any("error", err))
		if reserved && !m.sessionAbsent(ctx, args.Key) {
			// tmux may have made the session before it failed: the start is unknown, the reserve keeps the folder, and its intent stays
			// for recoverIntents (D-143). The shell stays under the watch meanwhile: when recoverIntents finds the session live, the
			// watch closes it by the usual road once the session ends, and the reserve is released.
			m.settleGate(ctx, args.ContainerID, args.SessionID, shellUnknown)
			m.mu.Lock()
			m.shells[args.Key] = shellState{Key: args.Key, ConversationID: args.ConversationID, SessionID: args.SessionID, WorkID: args.WorkID, ContainerID: args.ContainerID, Generation: ref.Generation}
			m.mu.Unlock()
			return reasonShellStart
		}
		m.dropShellState(args.Key)
		m.cancelStartIf(ctx, reserved, args)
		return reasonShellStart
	}
	if reserved {
		// The session exists: the core is told, and a reply that says it withdrew the folder stops the shell at once.
		state, ok := m.settleGate(ctx, args.ContainerID, args.SessionID, shellLive)
		if !ok {
			// The outcome did not reach the core: the intent stays, and the next look settles it. The shell is left running as the reserve holds.
			state = shellLive
		} else {
			_ = os.Remove(m.intentPath(args.Key))
		}
		if state == shellRevoking {
			m.endShellStart(ctx, args, ref.Generation)
			return reasonShellGeneration
		}
	}
	// The binding is read again with the pane created: a folder that moved in between leaves a shell that only reads the old one, and it is
	// stopped now instead of waiting for the next look.
	after, err := sup.Host.Source.Workspace(ctx, args.ContainerID)
	if err != nil || after.Generation != ref.Generation || after.RealPath != ref.RealPath {
		m.endShellStart(ctx, args, ref.Generation)
		return reasonShellGeneration
	}
	m.mu.Lock()
	m.shells[args.Key] = shellState{Key: args.Key, ConversationID: args.ConversationID, SessionID: args.SessionID, WorkID: args.WorkID, ContainerID: args.ContainerID, Generation: ref.Generation}
	m.mu.Unlock()
	return ""
}

func (m *WorkSessions) writeShellState(s shellState) error {
	dir := m.shellDir(s.Key)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "state.json"), raw, 0o600)
}

// forgetShell removes what the computer keeps of a shell and kills what still carries its mark: the processes of a stopped shell that left the pane's group.
// The caller has the proof that the shell is over (the stop was confirmed or the session is gone): only then the work core is told "closed" and the
// reserve that held the folder goes (D-143). The processes that carried the mark are stopped BEFORE that word, so a release never passes over
// a leftover; a stop that is not proven never reaches this function and the reserve stays.
func (m *WorkSessions) forgetShell(key, sessionID string) {
	m.mu.Lock()
	known, had := m.shells[key]
	delete(m.shells, key)
	m.mu.Unlock()
	if !had {
		if raw, err := os.ReadFile(filepath.Join(m.shellDir(key), "state.json")); err == nil {
			_ = json.Unmarshal(raw, &known)
		}
	}
	if sessionID != "" {
		if n, err := reapMarked(sessionID); err != nil {
			m.log.Warn("work shell leftovers not looked for", slog.String("session", sessionID), slog.Any("error", err))
		} else if n > 0 {
			m.log.Warn("work shell leftovers stopped", slog.String("session", sessionID), slog.Int("processes", n))
		}
	}
	if known.ContainerID != "" {
		m.settleGate(context.Background(), known.ContainerID, known.SessionID, shellClosed)
	}
	// The state file goes with the shell; the session area is left for the host's own cleanup.
	_ = os.Remove(filepath.Join(m.shellDir(key), "state.json"))
}

// endShellStart ends a shell whose start the core withdrew or whose folder moved. The word "closed" goes only after the stop is confirmed;
// a stop that is not proven leaves the shell known to the watch, which tries again, and the reserve stays live at the core.
func (m *WorkSessions) endShellStart(ctx context.Context, args ws1.ShellStartArgs, generation int64) {
	if err := m.cfg.Runtime.Stop(ctx, args.Key); err != nil {
		m.log.WarnContext(ctx, "work shell stop not proven", slog.String("session", args.SessionID), slog.Any("error", err))
		m.mu.Lock()
		m.shells[args.Key] = shellState{Key: args.Key, ConversationID: args.ConversationID, SessionID: args.SessionID, WorkID: args.WorkID, ContainerID: args.ContainerID, Generation: generation}
		m.mu.Unlock()
		return
	}
	m.forgetShell(args.Key, args.SessionID)
}

// sessionAbsent reports whether the pane runtime proves that no session has key. A listing that fails proves nothing.
func (m *WorkSessions) sessionAbsent(ctx context.Context, key string) bool {
	live, err := m.listLive(ctx)
	if err != nil {
		return false
	}
	for _, s := range live {
		if s.Key == key {
			return false
		}
	}
	return true
}

// cancelStart settles the reserve of a start that did not take place and removes its intent.
func (m *WorkSessions) cancelStart(ctx context.Context, args ws1.ShellStartArgs) {
	m.settleGate(ctx, args.ContainerID, args.SessionID, shellCancelled)
	_ = os.Remove(m.intentPath(args.Key))
}

// cancelStartIf is cancelStart for a start that took a reserve.
func (m *WorkSessions) cancelStartIf(ctx context.Context, reserved bool, args ws1.ShellStartArgs) {
	if reserved {
		m.cancelStart(ctx, args)
	}
}

// dropShellState removes what the host keeps of a shell that never started.
func (m *WorkSessions) dropShellState(key string) {
	m.mu.Lock()
	delete(m.shells, key)
	m.mu.Unlock()
	_ = os.Remove(filepath.Join(m.shellDir(key), "state.json"))
}

// isShell reports whether key is a terminal of this computer.
func (m *WorkSessions) isShell(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.shells[key]
	return ok
}

// loadShells reads the shells a previous run of the program left.
func (m *WorkSessions) loadShells() {
	entries, err := os.ReadDir(filepath.Join(m.cfg.Root, "shells"))
	if err != nil {
		return
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(m.cfg.Root, "shells", e.Name(), "state.json"))
		var s shellState
		if err != nil || json.Unmarshal(raw, &s) != nil || s.Key != e.Name() || !orch.ValidWorkKey(s.Key) {
			continue
		}
		m.mu.Lock()
		m.shells[s.Key] = s
		m.mu.Unlock()
	}
}

// shellWatchLoop compares the folder generation of every live shell with the work core's. A folder that changed, a work the core no longer knows
// and a folder that no longer passes its check stop the shell: the person is not left with a terminal of a folder the work no longer has. The stop is the best effort of the group and the mark; a stop that is not proven keeps the shell and its reserve.
func (m *WorkSessions) shellWatchLoop(ctx context.Context) {
	sup := m.cfg.Shells
	if sup == nil || sup.Host == nil || sup.Host.Source == nil {
		return
	}
	every := sup.Interval
	if every <= 0 {
		every = 5 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		m.watchShellsOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// watchShellsOnce is one look of shellWatchLoop.
func (m *WorkSessions) watchShellsOnce(ctx context.Context) {
	m.recoverIntents(ctx)
	m.settleEndedShells(ctx)
	m.mu.Lock()
	shells := make([]shellState, 0, len(m.shells))
	for _, s := range m.shells {
		shells = append(shells, s)
	}
	m.mu.Unlock()
	for _, s := range shells {
		if s.Kind == ws1.KindComputer {
			continue
		}
		ref, err := m.cfg.Shells.Host.Source.Workspace(ctx, s.ContainerID)
		if err == nil && ref.Mode != workbridgev1.WorkspaceNone && ref.Generation == s.Generation {
			continue
		}
		if err != nil && ctx.Err() != nil {
			return
		}
		m.log.InfoContext(ctx, "work shell stopped: its folder binding changed", slog.String("session", s.SessionID))
		if err := m.stop(ctx, s.Key); err != nil {
			// The stop is not proven: the shell stays known and its reserve stays (live), the next look tries again. "closed" never
			// goes to the core for a shell that may still run (D-143).
			m.log.WarnContext(ctx, "work shell stop not proven", slog.String("session", s.SessionID), slog.Any("error", err))
			continue
		}
		m.forgetShell(s.Key, s.SessionID)
	}
}

// settleEndedShells settles the shells that ended by themselves (the owner typed exit) and tells the work core which shells exist, by tmux names; the
// core only adds the ones it did not know, so a lost message never lets a release pass over a live shell.
func (m *WorkSessions) settleEndedShells(ctx context.Context) {
	if m.gate() == nil {
		return
	}
	// The shells are read BEFORE the sessions are listed, so a shell started after the snapshot is never taken for one that ended.
	m.mu.Lock()
	shells := make([]shellState, 0, len(m.shells))
	for _, s := range m.shells {
		shells = append(shells, s)
	}
	m.mu.Unlock()
	live, err := m.listLive(ctx)
	if err != nil {
		return
	}
	alive := map[string]bool{}
	for _, s := range live {
		if s.Alive {
			alive[s.Key] = true
		}
	}
	byContainer := map[string][]string{}
	for _, s := range shells {
		if !alive[s.Key] {
			if _, err := os.Stat(m.intentPath(s.Key)); err == nil {
				continue // a start that may still come: recoverIntents decides
			}
			m.forgetShell(s.Key, s.SessionID)
			continue
		}
		if s.Kind != ws1.KindComputer {
			byContainer[s.ContainerID] = append(byContainer[s.ContainerID], s.Key)
		}
	}
	for container, names := range byContainer {
		callCtx, cancel := context.WithTimeout(ctx, gateTimeout)
		if err := m.gate().Report(callCtx, container, names); err != nil {
			m.log.WarnContext(ctx, "work shells not reported", slog.Any("error", err))
		}
		cancel()
	}
}

// markedPrefix is the environment entry that marks every process of a shell.
const markedPrefix = "BREANS_WORK_SHELL="

// reapMarked kills the processes of this user whose environment carries the mark of the shell id, and returns how many it signalled.
// It is the best effort of the stop: a process that cleared its own environment or left the owner's session is not found, and it goes on
// with the rights of the owner (the terminal is the owner's own shell, IMPL-071, owner decision of 15 November 2026).
func reapMarked(id string) (int, error) {
	if strings.TrimSpace(id) == "" {
		return 0, errors.New("empty shell id")
	}
	return killMarked(markedPrefix + id)
}
