package hostclient

import (
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

func TestDesktopWirePreservesPermissionInvalidationBoundary(t *testing.T) {
	at := time.Unix(5000, 0).UTC()
	d := wireDesktop(&clisupport.DesktopState{PermissionsChangedAt: at, Installed: true, Version: clisupport.DesktopVersion, GUISession: "present", Checks: map[string]clisupport.DesktopCheck{"accessibility": {Result: "ok", At: at.Add(-time.Second)}}})
	if !d.PermissionsChangedAt.Equal(at) || !d.Checks["accessibility"].At.Before(d.PermissionsChangedAt) {
		t.Fatal("host transport lost the boundary that invalidates an old successful check")
	}
}
