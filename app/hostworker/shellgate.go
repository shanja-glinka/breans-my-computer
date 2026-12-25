package hostworker

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
)

// ShellGrant is the answer of the work core to the request for the folder of a work: granted or not, the fixed word of a refusal and the state
// of the reserve now (empty when it is gone).
type ShellGrant struct {
	Granted    bool
	Reason     string
	Generation int64
	State      string
}

// ShellGate is the call of the host to the work core that takes the folder of a work for the terminal (IMPL-071, D-143). The work core is
// the one owner of the reserve: the host asks before it creates the tmux session, confirms after, asks again to see a withdrawal, and
// settles when the shell ends. Without a gate the terminal works as it did.
type ShellGate interface {
	// Reserve takes the folder for the shell with the reserve id; a repeat of the id answers with the reserve as it stands.
	Reserve(ctx context.Context, containerID, id, session, tmux string) (ShellGrant, error)
	// Settle reports live, closed, cancelled or unknown for the reserve and returns its state now.
	Settle(ctx context.Context, containerID, id, outcome string) (string, error)
	// State returns the state of the reserve, empty when it is gone.
	State(ctx context.Context, containerID, id string) (string, error)
	// Report tells the work core which shells exist, by their tmux names; it only adds the ones the core did not know.
	Report(ctx context.Context, containerID string, names []string) error
}

// shellIntent is what the host writes to its disk before it asks tmux to start a shell and removes after the work core has the outcome. After
// a restart a found intent is the proof that a start may have happened.
type shellIntent struct {
	ReserveID   string `json:"reserveId"`
	ContainerID string `json:"containerId"`
	Key         string `json:"key"`
	AtUnix      int64  `json:"atUnix"`
}

// The states of a reserve the host names to the work core: the words of the contract of the shell gate.
const (
	shellReserved  = "reserved"
	shellLive      = "live"
	shellClosed    = "closed"
	shellCancelled = "cancelled"
	shellRevoking  = "revoking"
	shellUnknown   = "unknown"
)

// gateTimeout bounds one call to the work core on the path of a shell.
const gateTimeout = 10 * time.Second

func (m *WorkSessions) intentPath(key string) string {
	return filepath.Join(m.shellDir(key), "intent.json")
}

// writeIntent records the intent of a start on the disk of the computer, flushed.
func (m *WorkSessions) writeIntent(in shellIntent) error {
	dir := m.shellDir(in.Key)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(m.intentPath(in.Key), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// settleGate reports an outcome of a reserve to the work core. A failure is logged: the reserve then stays at the core, which never frees
// the folder on silence.
func (m *WorkSessions) settleGate(ctx context.Context, containerID, id, outcome string) (string, bool) {
	gate := m.gate()
	if gate == nil || containerID == "" || id == "" {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), gateTimeout)
	defer cancel()
	state, err := gate.Settle(ctx, containerID, id, outcome)
	if err != nil {
		m.log.WarnContext(ctx, "work shell outcome not delivered", slog.String("reserve", id), slog.String("outcome", outcome), slog.Any("error", err))
		return "", false
	}
	return state, true
}

// gate returns the gate of the terminal, nil when the host has none.
func (m *WorkSessions) gate() ShellGate {
	if m.cfg.Shells == nil {
		return nil
	}
	return m.cfg.Shells.Gate
}

// recoverIntents settles the intents a previous run of the program left (D-143, r5 and r6). An intent whose tmux session exists is a live shell.
// One whose session does not exist proves nothing within the same boot of the system: the reserve becomes unknown and keeps the folder.
// An intent written before the boot of the system names a start that cannot be going on: the start did not take place.
func (m *WorkSessions) recoverIntents(ctx context.Context) {
	m.launchMu.Lock()
	defer m.launchMu.Unlock()
	gate := m.gate()
	if gate == nil {
		return
	}
	entries, err := os.ReadDir(filepath.Join(m.cfg.Root, "shells"))
	if err != nil {
		return
	}
	live := map[string]bool{}
	if sessions, err := m.listLive(ctx); err == nil {
		for _, s := range sessions {
			if s.Alive {
				live[s.Key] = true
			}
		}
	} else {
		return
	}
	boot, bootErr := bootTimeFn()
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(m.cfg.Root, "shells", e.Name(), "intent.json"))
		if err != nil {
			continue
		}
		var in shellIntent
		if json.Unmarshal(raw, &in) != nil || in.Key != e.Name() || in.ReserveID == "" {
			continue
		}
		outcome := shellUnknown
		switch {
		case live[in.Key]:
			outcome = shellLive
		case bootErr == nil && time.Unix(in.AtUnix, 0).Before(boot):
			outcome = shellCancelled
		}
		if _, ok := m.settleGate(ctx, in.ContainerID, in.ReserveID, outcome); !ok {
			continue
		}
		switch outcome {
		case shellLive:
			_ = os.Remove(m.intentPath(in.Key))
			m.watchShell(in.Key)
		case shellCancelled:
			_ = os.Remove(m.intentPath(in.Key))
			m.dropShellState(in.Key)
		}
		// An unknown outcome keeps its intent: a later look finds the session if the start was only late.
	}
}

// watchShell puts a shell the intent proved live under the watch when it is not there yet: the state file written before the start names it.
// Without it a reserve that was settled live would stay so until the program restarted, after the session had ended.
func (m *WorkSessions) watchShell(key string) {
	m.mu.Lock()
	_, known := m.shells[key]
	m.mu.Unlock()
	if known {
		return
	}
	raw, err := os.ReadFile(filepath.Join(m.shellDir(key), "state.json"))
	if err != nil {
		return
	}
	var s shellState
	if json.Unmarshal(raw, &s) != nil || s.Key != key || !orch.ValidWorkKey(s.Key) {
		return
	}
	m.mu.Lock()
	m.shells[key] = s
	m.mu.Unlock()
}

// bootTimeFn reads the boot time of the system; tests replace it.
var bootTimeFn = bootTime //nolint:gochecknoglobals // a seam of the tests, never written otherwise
