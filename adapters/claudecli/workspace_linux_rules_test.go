package claudecli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// The path of a Unix socket holds 107 bytes on Linux, and Claude Code puts the sockets of its sandbox into its TMPDIR.
func TestLinuxTurnGivesTheCLIAShortTemporaryDirectory(t *testing.T) {
	t.Parallel()
	ws := workProfile(t, "write")
	env := workSettingsFor("linux", ws, nil, "/tmp/bp384584766", nil)["env"].(map[string]string)
	if socket := env["TMPDIR"] + "/claude-http-0123456789abcdef.sock"; !strings.HasPrefix(env["TMPDIR"], "/tmp/bp384584766/claude-") || len(socket) > 107 {
		t.Fatalf("the socket of the sandbox would be %s", socket)
	}
	if mac := workSettingsFor("darwin", ws, nil, "/private/tmp/bp1", nil)["env"].(map[string]string); mac["TMPDIR"] != filepath.Join(ws.Session, "tmp") {
		t.Fatalf("the directory of macOS changed: %s", mac["TMPDIR"])
	}
}

// The scrub of Claude Code opens the owner's home for writing on Linux; there the settings name what the tools must not see.
func TestLinuxTurnHidesTheEnvironmentWithoutTheScrub(t *testing.T) {
	t.Parallel()
	env := []string{"PATH=/usr/bin", "HOME=/home/ann", "LC_ALL=C", "ANTHROPIC_API_KEY=secret", "GITHUB_TOKEN=secret", "GITHUB_TOKEN=again", "bad name=1"}
	add, hidden := hideEnv("linux", "write", env)
	if len(add) != 0 || !slices.Equal(hidden[:2], []string{"ANTHROPIC_API_KEY", "GITHUB_TOKEN"}) || slices.Contains(hidden, "PATH") {
		t.Fatalf("added %v, hidden %v", add, hidden)
	}
	// A profile launcher sets its credential after this program started it: it is named although nobody has seen it yet, and once.
	if n := len(slices.Compact(slices.Sorted(slices.Values(hidden)))); n != len(hidden) || !slices.Contains(hidden, "ANTHROPIC_AUTH_TOKEN") {
		t.Fatalf("%d names, %d of them different: %v", len(hidden), n, hidden)
	}
	sandbox := workSettingsFor("linux", workProfile(t, "write"), nil, "/tmp/bp1", hidden)["sandbox"].(map[string]any)
	names := sandbox["credentials"].(map[string]any)["envVars"].([]map[string]string)
	if len(names) != len(hidden) || names[0]["name"] != "ANTHROPIC_API_KEY" || names[0]["mode"] != "deny" {
		t.Fatalf("hidden in the sandbox: %v", names)
	}
	for _, tc := range []struct{ goos, mode string }{{"darwin", "write"}, {"linux", workbridgev1.WorkspaceNone}} {
		if add, hidden := hideEnv(tc.goos, tc.mode, env); !slices.Equal(add, []string{scrubEnv}) || hidden != nil {
			t.Errorf("%s, mode %q: added %v, hidden %v", tc.goos, tc.mode, add, hidden)
		}
	}
}

func TestNewCLITmpMakesTheDirectoryOfTheShell(t *testing.T) {
	t.Parallel()
	base, tmpdir, err := newCLITmp()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(base) }()
	if info, err := os.Stat(tmpdir); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("%s: %v %v", tmpdir, info, err)
	}
}
