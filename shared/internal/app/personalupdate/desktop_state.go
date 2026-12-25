package personalupdate

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

// DesktopState reads the last actual check, including a capability that was lost across process restarts.
func (s State) DesktopState() (*clisupport.DesktopState, error) {
	path := filepath.Join(s.Dir, "desktop.json")
	if err := (Layout{Home: filepath.Dir(s.Dir)}).checkReal(path); err != nil {
		return nil, err
	}
	raw, err := readRegularCapped(path, MaxToolsManifestBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var d clisupport.DesktopState
	if err := json.Unmarshal(raw, &d); err != nil || !clisupport.ValidDesktopHistory(&d) {
		return nil, ErrDamaged
	}
	return &d, nil
}

// SaveDesktopState serializes bounded summary writes and preserves the newest permission boundary and check times.
// It never stores desktop content or screenshot data; another process holding the state lock returns ErrBusy.
func (s State) SaveDesktopState(d *clisupport.DesktopState) error {
	if d == nil || !clisupport.ValidDesktop(d) {
		return ErrPayload
	}
	path := filepath.Join(s.Dir, "desktop.json")
	if err := (Layout{Home: filepath.Dir(s.Dir)}).checkReal(path); err != nil {
		return err
	}
	lock, free, err := s.TryLock("desktop-state.lock")
	if err != nil {
		return err
	}
	if !free {
		return ErrBusy
	}
	defer func() { _ = lock.Release() }()
	current, err := s.DesktopState()
	if err != nil {
		return err
	}
	if current != nil {
		// A concurrent shell command may have opened settings while a daemon check was reading the tree.
		// Its newer invalidation boundary must survive an older writer's eventual atomic rename.
		if current.PermissionsChangedAt.After(d.PermissionsChangedAt) {
			d.PermissionsChangedAt = current.PermissionsChangedAt
		}
		for capability, previous := range current.Checks {
			check, exists := d.Checks[capability]
			if !exists || previous.At.After(check.At) {
				if d.Checks == nil {
					d.Checks = map[string]clisupport.DesktopCheck{}
				}
				d.Checks[capability] = previous
			} else if check.Result == "failed" && (previous.Result == "ok" || previous.Result == "lost") {
				check.Result = "lost"
				d.Checks[capability] = check
			}
		}
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return writeFileAtomic(path, raw)
}
