package worksession_test

import (
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
)

// TestStartArgvScopesOnlyTheServerStart checks the command that creates a tmux server: with a scope launcher it runs in its
// own systemd user scope before the tmux command, and without one the argv is the plain tmux call (IMPL-059 B15c). The
// launcher is the one given, so a launcher found on PATH is used as found.
func TestStartArgvScopesOnlyTheServerStart(t *testing.T) {
	t.Parallel()
	args := []string{"new-session", "-d", "-s", "ws", "--", "/bin/prog"}
	plain := worksession.StartArgv("/usr/bin/tmux", "/etc/tmux.conf", "/run/sock", "", args)
	wantPlain := []string{"/usr/bin/tmux", "-S", "/run/sock", "-f", "/etc/tmux.conf", "new-session", "-d", "-s", "ws", "--", "/bin/prog"}
	if !slices.Equal(plain, wantPlain) {
		t.Fatalf("plain argv = %v", plain)
	}
	scoped := worksession.StartArgv("/usr/bin/tmux", "/etc/tmux.conf", "/run/sock", "/usr/bin/systemd-run", args)
	wantScoped := append([]string{"/usr/bin/systemd-run", "--user", "--scope", "--quiet", "--"}, wantPlain...)
	if !slices.Equal(scoped, wantScoped) {
		t.Fatalf("scoped argv = %v", scoped)
	}
	onPath := worksession.StartArgv("/usr/bin/tmux", "/etc/tmux.conf", "/run/sock", "/opt/bin/systemd-run", args)
	if onPath[0] != "/opt/bin/systemd-run" || len(onPath) != len(wantScoped) {
		t.Fatalf("launcher from PATH not used: %v", onPath)
	}
	if worksession.ServerScopeLauncher != "/usr/bin/systemd-run" {
		t.Fatalf("launcher = %s", worksession.ServerScopeLauncher)
	}
}
