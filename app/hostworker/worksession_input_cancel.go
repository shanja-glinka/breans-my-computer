package hostworker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// cancelInput fences the exact queued/native input. A control receipt is not
// proof that the native turn stopped. The original input reports that outcome.
func (m *WorkSessions) cancelInput(ctx context.Context, args ws1.InputCancelArgs) string {
	if !orch.ValidWorkKey(args.Key) || args.CommandID == "" || args.SourceMessageID == "" || args.Reason != "message_basis_changed" {
		return "invalid_args"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	m.inputMu.Lock()
	defer m.inputMu.Unlock()
	m.mu.Lock()
	var in *hostInput
	for _, candidate := range m.inputs {
		if candidate.Args.CommandID == args.CommandID && candidate.Args.SessionID == args.SessionID && candidate.Args.SourceMessageID == args.SourceMessageID && candidate.Args.Key == args.Key {
			in = candidate
			break
		}
	}
	m.mu.Unlock()
	if err := m.persistInputInvalidation(args); err != nil {
		return "input_outcome_unknown"
	}
	if err := m.dirtyInputContext(args.Key, args.Workspace); err != nil {
		return "input_outcome_unknown"
	}
	if in == nil {
		return "input_outcome_unknown"
	}
	if terminalInput(in.Status) {
		return ""
	}
	in.Invalidated = true
	m.releaseWorkReads(in.CommandID)
	if in.Status == ws1.InputQueued {
		m.undeliver(in, args.Reason)
		if err := m.persistInput(in); err != nil {
			return "input_outcome_unknown"
		}
		return ""
	}
	// Capture the original native turn, then read through the journal again.
	// Manual input and automatic typing share inputMu, so the proof cannot be
	// invalidated by a terminal byte write between this check and Interrupt.
	m.follow(ctx, in)
	if terminalInput(in.Status) {
		if err := m.persistInput(in); err != nil {
			return "input_outcome_unknown"
		}
		return ""
	}
	m.mu.Lock()
	lastManual := m.keyed[args.Key]
	m.mu.Unlock()
	matching := in.canInterrupt && !lastManual.After(in.Typed) && in.TurnID != "" && in.tracker != nil
	if matching {
		turns := in.tracker.Turns()
		matching = len(turns) > 0 && turns[len(turns)-1].ID == in.TurnID && !turns[len(turns)-1].Done && sameMessage(turns[len(turns)-1].User, in.Args.Text)
	}
	readiness, err := m.cfg.Runtime.Readiness(ctx, args.Key)
	if !matching || err != nil || readiness != ports.InputBusy {
		m.undeliver(in, "input_outcome_unknown")
		if err := m.persistInput(in); err != nil {
			return "input_outcome_unknown"
		}
		return ""
	}
	if err := m.cfg.Runtime.Interrupt(ctx, args.Key); err != nil {
		m.undeliver(in, "input_outcome_unknown")
		if err := m.persistInput(in); err != nil {
			return "input_outcome_unknown"
		}
		return ""
	}
	// The next journal poll observes aborted/completed. Persist invalidation
	// now so restart cannot publish the original turn as a current answer.
	if err := m.persistInput(in); err != nil {
		return "input_outcome_unknown"
	}
	return ""
}

// persistInput writes the existing bounded input journal atomically; an old
// record must not replace the cancellation fence after a worker restart.
func (m *WorkSessions) persistInput(in *hostInput) error {
	m.mu.Lock()
	snapshot := *in
	m.mu.Unlock()
	return writeState(filepath.Join(m.inputsDir(), snapshot.CommandID+".json"), &snapshot)
}

func (m *WorkSessions) inputInvalidationPath(commandID string) string {
	digest := sha256.Sum256([]byte(commandID))
	return filepath.Join(m.stateDir(), "input-invalidations", hex.EncodeToString(digest[:])+".json")
}

func (m *WorkSessions) persistInputInvalidation(args ws1.InputCancelArgs) error {
	path := m.inputInvalidationPath(args.CommandID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeState(path, args)
}

func (m *WorkSessions) inputInvalidated(args ws1.InputArgs) (bool, error) {
	raw, err := os.ReadFile(m.inputInvalidationPath(args.CommandID))
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var saved ws1.InputCancelArgs
	if json.Unmarshal(raw, &saved) != nil {
		return false, orch.ErrInvalid
	}
	if saved.CommandID != args.CommandID || saved.SessionID != args.SessionID || saved.Key != args.Key || saved.SourceMessageID != args.SourceMessageID {
		return false, orch.ErrIdempotencyConflict
	}
	return true, nil
}

func (m *WorkSessions) inputContextPath(key, workspace string) string {
	if workspace == "" {
		workspace = key
	}
	digest := sha256.Sum256([]byte(workspace))
	return filepath.Join(m.stateDir(), "dirty-input-contexts", hex.EncodeToString(digest[:])+".json")
}

func (m *WorkSessions) dirtyInputContext(key, workspace string) error {
	path := m.inputContextPath(key, workspace)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeState(path, struct {
		Dirty bool `json:"dirty"`
	}{true})
}

func (m *WorkSessions) inputContextDirty(args ws1.InputArgs) bool {
	_, err := os.Stat(m.inputContextPath(args.Key, args.Workspace))
	// A read failure cannot certify that a native context is safe to reuse.
	return err == nil || !os.IsNotExist(err)
}
