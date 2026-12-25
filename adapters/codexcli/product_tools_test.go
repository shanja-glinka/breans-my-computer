package codexcli

import (
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestProductFilesystemPreservesDeniedPathIdentityAndDeduplicates(t *testing.T) {
	home := `/tmp/impl058 home . "quoted"`
	credentialHome := `/tmp/codex home . "quoted"`
	paths := []struct {
		path string
		key  string
	}{
		{`/tmp/with.dot`, `"/tmp/with.dot"`},
		{`/tmp/with space`, `"/tmp/with space"`},
		{`/tmp/with"quote`, `"/tmp/with\"quote"`},
		{`/tmp/with\backslash`, `"/tmp/with\\backslash"`},
		{`/tmp/equals=table[]`, `"/tmp/equals=table[]"`},
		{"/tmp/control-\x01", `"/tmp/control-\u0001"`},
		{`/tmp/кириллица`, `"/tmp/кириллица"`},
		{home, `"/tmp/impl058 home . \"quoted\""`},
		{credentialHome, `"/tmp/codex home . \"quoted\""`},
	}
	turn := ports.Turn{
		Home:           home,
		CredentialHome: credentialHome,
		ToolDenyPaths:  []string{`/proc`, home, credentialHome, paths[0].path, paths[1].path, paths[2].path, paths[3].path, paths[4].path, paths[5].path, paths[6].path},
	}
	filesystem := productFilesystem(turn)
	for _, base := range []string{
		`":root"="deny"`,
		`":minimal"="read"`,
		`":workspace_roots"={"."="read"}`,
		`"/proc"="deny"`,
	} {
		if count := strings.Count(filesystem, base); count != 1 {
			t.Fatalf("base filesystem policy %q appears %d times in %s", base, count, filesystem)
		}
	}
	for _, item := range paths {
		if got := productFilesystemKey(item.path); got != item.key {
			t.Errorf("TOML key for path %q = %q, want %q", item.path, got, item.key)
		}
		entry := item.key + `="deny"`
		if count := strings.Count(filesystem, entry); count != 1 {
			t.Errorf("deny entry for exact path %q appears %d times in %s", item.path, count, filesystem)
		}
	}
	if count := strings.Count(filesystem, `"/proc"="deny"`); count != 1 {
		t.Errorf("base /proc denial was not deduplicated: count=%d in %s", count, filesystem)
	}
	filesystemSettings := 0
	for _, setting := range productSettings(turn) {
		if strings.HasPrefix(setting, "permissions.breans.filesystem=") {
			filesystemSettings++
		}
	}
	if filesystemSettings != 1 {
		t.Fatalf("expected one complete filesystem TOML value, got %d", filesystemSettings)
	}
}
