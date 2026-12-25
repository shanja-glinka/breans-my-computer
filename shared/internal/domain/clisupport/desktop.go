package clisupport

import (
	"errors"
	"time"
)

// ErrNoDesktopSession means the login manager confirmed that the owner has no active graphical session.
var ErrNoDesktopSession = errors.New("desktop GUI session: absent")

// ErrDesktopRuntime reports an unmet shared library requirement without returning OS diagnostics to the viewer.
var ErrDesktopRuntime = errors.New("incompatible desktop runtime")

// DesktopTool is the sole desktop tool allowed in a signed personal release.
const DesktopTool = "agent-desktop"

// DesktopVersion pins the native desktop tool independently of provider CLIs (D-155).
const DesktopVersion = "1.4.0"

// CodexDesktopAction serves Codex Computer Use through the host's local GUI lease.
const CodexDesktopAction = "codex-computer-use"

// CodexDesktopCatalogueAction serves only the native app catalogue in a persistent computer session.
const CodexDesktopCatalogueAction = "codex-computer-use-catalogue"

// ManagedDesktopCooperator is the role wrapper mode for a persistent computer session, where window images are unavailable.
const ManagedDesktopCooperator = "cooperator"

// DesktopCheck records an actual capability check, independently of installation or an open settings window.
type DesktopCheck struct {
	Result string    `json:"result"`
	At     time.Time `json:"at"`
}

// DesktopState describes the managed tool, graphical session and the latest evidence of access.
type DesktopState struct {
	// PermissionsChangedAt invalidates checks started before the latest permission or tool change.
	PermissionsChangedAt time.Time               `json:"permissionsChangedAt,omitzero"`
	Installed            bool                    `json:"installed"`
	Version              string                  `json:"version,omitempty"`
	GrantedBinary        string                  `json:"grantedBinary,omitempty"`
	GUISession           string                  `json:"guiSession"`
	Checks               map[string]DesktopCheck `json:"checks,omitempty"`
	Limits               []string                `json:"limits,omitempty"`
}

// ValidDesktop bounds an untrusted host report and checks its closed state values.
func ValidDesktop(d *DesktopState) bool {
	return ValidDesktopHistory(d) && (d == nil || !d.Installed || d.Version == DesktopVersion)
}

// ValidDesktopHistory validates persisted evidence without discarding a formerly installed tool version.
// Historical versions never select an executable or count as current installation readiness.
func ValidDesktopHistory(d *DesktopState) bool {
	if d == nil {
		return true
	}
	if (d.GUISession != "present" && d.GUISession != "absent" && d.GUISession != "unknown") ||
		len(d.Version) > 100 || len(d.GrantedBinary) > 256 || len(d.Limits) > 16 || len(d.Checks) > 2 ||
		(d.Installed && d.Version == "") {
		return false
	}
	for key, c := range d.Checks {
		if (key != "accessibility" && key != "screen_recording") || c.At.IsZero() ||
			(c.Result != "unknown" && c.Result != "ok" && c.Result != "failed" && c.Result != "lost") {
			return false
		}
	}
	for _, limit := range d.Limits {
		if len(limit) > 64 {
			return false
		}
	}
	return true
}
