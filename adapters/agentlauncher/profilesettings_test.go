package agentlauncher

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// TestProfileSettingsArgvStdinAndExitCodes: the client calls the root launcher with the session root, the CLI folder and the
// principal in argv, the settings only on stdin, and reads exit 126 as a refusal (IMPL-059 B8d2a).
func TestProfileSettingsArgvStdinAndExitCodes(t *testing.T) {
	sessions := t.TempDir()
	root := filepath.Join(sessions, "r1")
	cli := filepath.Join(root, "home", ".claude")
	payload := []byte(`{"theme":"dark"}`)
	sudo, out := syncSudo(t, "0")
	l := New(Config{Sudo: sudo, Launcher: "/launch", Sessions: sessions})
	if err := l.ProfileSettings(context.Background(), root, cli, "h-claude", payload, nil); err != nil {
		t.Fatal(err)
	}
	argv, _ := os.ReadFile(out + ".argv")
	if want := "-n\n/launch\nprofile-settings\n--session-root\n" + root + "\n--cli\n" + cli + "\n--principal\nh-claude\n"; string(argv) != want {
		t.Fatalf("argv: %q", argv)
	}
	if stdin, _ := os.ReadFile(out + ".stdin"); string(stdin) != `{"settings":{"theme":"dark"}}` {
		t.Fatalf("stdin: %q", stdin)
	}
	sudo, _ = syncSudo(t, "126")
	l = New(Config{Sudo: sudo, Launcher: "/launch", Sessions: sessions})
	if err := l.ProfileSettings(context.Background(), root, cli, "h-claude", payload, nil); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("exit 126 must read as a refusal, got %v", err)
	}
	sudo, _ = syncSudo(t, "1")
	l = New(Config{Sudo: sudo, Launcher: "/launch", Sessions: sessions})
	if err := l.ProfileSettings(context.Background(), root, cli, "h-claude", payload, nil); err == nil || strings.Contains(err.Error(), "refused") {
		t.Fatalf("exit 1 must read as a failure, got %v", err)
	}
}

// refusal is one call that the client refuses before the launcher runs.
type refusal struct {
	name, root, cli, principal string
	payload                    []byte
}

// TestProfileSettingsRefusesWhatTheLauncherWouldBeforeRunningIt: a bad folder, principal, size or payload never reaches sudo.
func TestProfileSettingsRefusesWhatTheLauncherWouldBeforeRunningIt(t *testing.T) {
	sessions := t.TempDir()
	root := filepath.Join(sessions, "r1")
	cli := filepath.Join(root, "home", ".claude")
	big := []byte(`{"x":"` + strings.Repeat("a", maxProfileSettings) + `"}`)
	cases := []refusal{
		{"no principal", root, cli, "", []byte(`{"a":1}`)},
		{"cli of another root", root, filepath.Join(sessions, "r2", "home", ".claude"), "h-claude", []byte(`{"a":1}`)},
		{"folder outside sessions", root, "/etc", "h-claude", []byte(`{"a":1}`)},
		{"root outside sessions", sessions, cli, "h-claude", []byte(`{"a":1}`)},
		{"empty payload", root, cli, "h-claude", nil},
		{"payload too large", root, cli, "h-claude", big},
		{"payload not an object", root, cli, "h-claude", []byte(`[1]`)},
		{"payload empty object", root, cli, "h-claude", []byte(`{}`)},
		{"payload null", root, cli, "h-claude", []byte(`null`)},
		{"payload not json", root, cli, "h-claude", []byte(`{"a":`)},
	}
	sudo, out := syncSudo(t, "0")
	l := New(Config{Sudo: sudo, Launcher: "/launch", Sessions: sessions})
	for _, tc := range cases {
		if err := l.ProfileSettings(context.Background(), tc.root, tc.cli, tc.principal, tc.payload, nil); err == nil {
			t.Fatalf("%s: accepted", tc.name)
		}
	}
	if _, err := os.Stat(out + ".argv"); err == nil {
		t.Fatal("a refused call reached sudo")
	}
	// The MCP member is refused by the same rules (IMPL-059 B8d2c): not an object, empty only as "absent", or too large.
	for name, mcp := range map[string][]byte{
		"mcp not an object": []byte(`[1]`), "mcp null": []byte(`null`), "mcp not json": []byte(`{"a":`),
		"mcp too large": []byte(`{"x":"` + strings.Repeat("a", maxProfileMCP) + `"}`),
	} {
		if err := l.ProfileSettings(context.Background(), root, cli, "h-claude", []byte(`{"a":1}`), mcp); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	if _, err := os.Stat(out + ".argv"); err == nil {
		t.Fatal("a refused MCP member reached sudo")
	}
}

// TestProfileSettingsSendsTheMCPMemberBesideTheSettings: one call carries both objects on stdin, as the launcher's input
// {"settings": ..., "mcp": ...}; the MCP member is absent when the launch has no servers (IMPL-059 B8d2c).
func TestProfileSettingsSendsTheMCPMemberBesideTheSettings(t *testing.T) {
	sessions := t.TempDir()
	root := filepath.Join(sessions, "r1")
	cli := filepath.Join(root, "home", ".claude")
	sudo, out := syncSudo(t, "0")
	l := New(Config{Sudo: sudo, Launcher: "/launch", Sessions: sessions})
	if err := l.ProfileSettings(context.Background(), root, cli, "h-claude", []byte(`{"theme":"dark"}`), []byte(`{"mcpServers": {"docs": {"type": "http"}}}`)); err != nil {
		t.Fatal(err)
	}
	if stdin, _ := os.ReadFile(out + ".stdin"); string(stdin) != `{"settings":{"theme":"dark"},"mcp":{"mcpServers":{"docs":{"type":"http"}}}}` {
		t.Fatalf("stdin: %q", stdin)
	}
}

// TestInstallProfileSettingsUsesTheSessionRootOfTheWorkFolder: the isolation installs into the root of the work folder, for
// the CLI folder of that root's home (IMPL-059 B8d2a).
func TestInstallProfileSettingsUsesTheSessionRootOfTheWorkFolder(t *testing.T) {
	sessions := t.TempDir()
	root := filepath.Join(sessions, "r1")
	sudo, out := syncSudo(t, "0")
	var iso ports.WorkSessionIsolation = WorkSessions{L: New(Config{Sudo: sudo, Launcher: "/launch", Sessions: sessions})}
	if err := iso.InstallProfileSettings(context.Background(), filepath.Join(root, "work"), "h-claude", []byte(`{"a":1}`), nil); err != nil {
		t.Fatal(err)
	}
	argv, _ := os.ReadFile(out + ".argv")
	if want := "-n\n/launch\nprofile-settings\n--session-root\n" + root + "\n--cli\n" + filepath.Join(root, "home", ".claude") + "\n--principal\nh-claude\n"; string(argv) != want {
		t.Fatalf("argv: %q", argv)
	}
}

// TestShareLeavesEntriesOfAnotherOwnerAlone: Share widens only the entries the host worker owns, so the root-owned settings
// folder and file keep their modes (IMPL-059 B8d2a). Owning files as another user needs root, so elsewhere it is skipped.
func TestShareLeavesEntriesOfAnotherOwnerAlone(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("owning files as another user needs root (run it on the Linux host smoke)")
	}
	sessions := t.TempDir()
	root := filepath.Join(sessions, "r1")
	folder := filepath.Join(root, "profile")
	target := filepath.Join(folder, "settings.json")
	if err := os.MkdirAll(filepath.Join(root, "work"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(folder, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(`{"a":1}`), 0o640); err != nil {
		t.Fatal(err)
	}
	// Owned by uid 1, which is not the host worker (uid 0 here): neither the folder nor the file is the host's.
	for _, path := range []string{folder, target} {
		if err := os.Lchown(path, 1, 1); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(folder, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o640); err != nil {
		t.Fatal(err)
	}
	l := New(Config{Sessions: sessions})
	if err := l.Share(filepath.Join(root, "work")); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{folder: 0o750, target: 0o640} {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Fatalf("%s mode %o after Share, want %o", path, got, want)
		}
	}
}
