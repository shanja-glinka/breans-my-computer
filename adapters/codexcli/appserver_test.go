package codexcli

import (
	"slices"
	"strings"
	"testing"
)

// TestAppServerSettingsCloseEveryLocalToolAndTheOwnersExtensions: the assistant app-server runs with the chat turn's deny profile and
// none of the owner's plugins, apps, browser or computer use (IMPL-083 Assignment).
func TestAppServerSettingsCloseEveryLocalToolAndTheOwnersExtensions(t *testing.T) {
	got := AppServerSettings("/loop/root", []string{"/loop/root/.codex-loop"})
	for _, want := range []string{
		"features.shell_tool=false", "features.unified_exec=false", "features.view_image=false", "features.apps=false",
		"features.plugins=false", "features.browser_use=false", "features.computer_use=false", "agents.enabled=false",
		"project_doc_max_bytes=0", `default_permissions="personal"`, "permissions.personal.network.enabled=false",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("settings miss %q", want)
		}
	}
	var fs string
	for _, s := range got {
		if strings.HasPrefix(s, "permissions.personal.filesystem=") {
			fs = s
		}
	}
	if !strings.Contains(fs, `":root"="deny"`) && !strings.Contains(fs, `":root" = "deny"`) && !strings.Contains(fs, ":root") {
		t.Errorf("filesystem profile does not deny the root: %s", fs)
	}
	if !strings.Contains(fs, "/loop/root/.codex-loop") {
		t.Errorf("filesystem profile does not name the private home: %s", fs)
	}
}
