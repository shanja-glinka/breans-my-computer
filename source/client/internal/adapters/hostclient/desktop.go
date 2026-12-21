package hostclient

import (
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
)

func wireDesktop(d *clisupport.DesktopState) *personalv1.DesktopState {
	if d == nil {
		return nil
	}
	out := &personalv1.DesktopState{PermissionsChangedAt: d.PermissionsChangedAt, Installed: d.Installed, Version: d.Version, GrantedBinary: d.GrantedBinary, GUISession: d.GUISession, Limits: append([]string(nil), d.Limits...), Checks: map[string]personalv1.DesktopCheck{}}
	for key, check := range d.Checks {
		out.Checks[key] = personalv1.DesktopCheck{Result: check.Result, At: check.At}
	}
	return out
}
