package codexcli

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// The profile of a turn whose folder, session area and CLI lie in the owner's home, which the turn closes by name.
func homeProfile(mode string) (ws orch.WorkspaceProfile, deny []string) {
	return orch.WorkspaceProfile{
		Mode: mode, Folder: "/home/ann/project", Session: "/home/ann/.local/share/breans/turn/tools", ReadRoots: []string{"/usr/local"}, GitReads: []string{"/home/ann/repo/.git/objects"},
		DenyPaths: []string{"/home/ann/.ssh", "/srv/closed"}, Program: "/home/ann/.local/share/breans/cli/codex/bin/codex",
	}, []string{"", "/home/ann", "/home/ann/.codex"}
}

func filesystemOf(t *testing.T, settings []string) string {
	t.Helper()
	for _, s := range settings {
		if value, ok := strings.CutPrefix(s, "permissions.work.filesystem="); ok {
			return value
		}
	}
	t.Fatal("no filesystem profile")
	return ""
}

// On Linux a rule that closes a directory closes everything in it that may only be read, the CLI itself included: the home that holds the
// opened places gets no rule, because the root is closed anyway.
func TestLinuxProfileKeepsTheOpenedPlacesOfAClosedHomeOpen(t *testing.T) {
	t.Parallel()
	ws, deny := homeProfile("read")
	linux := filesystemOf(t, workspaceSettingsFor("linux", ws, deny))
	for _, want := range []string{`":root"="deny"`, `"/home/ann/.local/share/breans/cli/codex/bin/codex"="read"`, `"/home/ann/repo/.git/objects"="read"`, `"/home/ann/.ssh"="deny"`, `"/home/ann/.codex"="deny"`, `"/srv/closed"="deny"`} {
		if !strings.Contains(linux, want) {
			t.Errorf("missing %s in %s", want, linux)
		}
	}
	if strings.Contains(linux, `"/home/ann"="deny"`) {
		t.Errorf("the rule for the home closes the project in it: %s", linux)
	}
	// macOS reads the most exact rule first and starts no second copy of the CLI: nothing changes there.
	mac := filesystemOf(t, workspaceSettingsFor("darwin", ws, deny))
	if !strings.Contains(mac, `"/home/ann"="deny"`) || strings.Contains(mac, "cli/codex") {
		t.Errorf("the profile of macOS changed: %s", mac)
	}
	for goos, profile := range map[string]string{"linux": linux, "darwin": mac} {
		if strings.Contains(profile, "/proc") {
			t.Errorf("%s: Codex refuses a profile with a rule for /proc: %s", goos, profile)
		}
	}
}

func TestClosedByRuleDropsOnlyTheDirectoriesTheRootAlreadyCloses(t *testing.T) {
	t.Parallel()
	opened := []string{"/home/ann/project", "/opt/tools"}
	got := closedByRule([]string{"/home/ann", "", "/home/ann/.ssh", "/home", "/opt/tools/private", "/home/ann/project/secret"}, opened)
	// /opt/tools/private and the secret lie in opened places: without a rule of their own they would be open.
	if want := []string{"/home/ann/.ssh", "/opt/tools/private", "/home/ann/project/secret"}; !slices.Equal(got, want) {
		t.Fatalf("rules %v, want %v", got, want)
	}
	// A closed directory inside an opened one keeps its rule even when it holds an opened place itself: closed wins.
	if got := closedByRule([]string{"/opt/tools/a"}, []string{"/opt/tools", "/opt/tools/a/b"}); !slices.Equal(got, []string{"/opt/tools/a"}) {
		t.Fatalf("rules %v", got)
	}
}

// A home moved to another disk is reached through a link, while the places a turn opens are real paths.
func TestLinuxProfileFollowsTheLinkOfTheHome(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	disk, home := filepath.Join(root, "disk", "ann"), filepath.Join(root, "ann")
	if err := errors.Join(os.MkdirAll(filepath.Join(disk, ".codex"), 0o700), os.Symlink(disk, home)); err != nil {
		t.Fatal(err)
	}
	ws, _ := homeProfile("read")
	ws.Folder = filepath.Join(disk, "project")
	profile := filesystemOf(t, workspaceSettingsFor("linux", ws, []string{home, filepath.Join(home, ".codex")}))
	if strings.Contains(profile, `"`+disk+`"="deny"`) || strings.Contains(profile, `"`+home+`"`) {
		t.Errorf("the rule for the home closes the project in it: %s", profile)
	}
	if !strings.Contains(profile, `"`+filepath.Join(disk, ".codex")+`"="deny"`) {
		t.Errorf("a closed directory of the home lost its rule: %s", profile)
	}
}

// In a box .git is a file: a rule for a path under it makes Codex on Linux fail before the command.
func TestLinuxProfileOfABoxHasNoRuleUnderTheGitFile(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, ".git"), []byte("gitdir: /repo/.git/worktrees/b1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ws, _ := homeProfile("write")
	ws.Folder, ws.DenyGlobs = folder, orch.WorkspaceDenyGlobs()
	ws.ReadOnly = []string{filepath.Join(folder, ".git"), filepath.Join(folder, ".git", "hooks"), filepath.Join(folder, ".claude")}
	profile := filesystemOf(t, workspaceSettingsFor("linux", ws, nil))
	if strings.Contains(profile, `".git/hooks"`) || strings.Contains(profile, `".git/breans"`) {
		t.Errorf("a rule under the git file: %s", profile)
	}
	if !strings.Contains(profile, `".git"="read"`) || !strings.Contains(profile, `".claude"="read"`) {
		t.Errorf("a protected path lost its rule: %s", profile)
	}
}

// The tools may read the program file of Codex, and never a script that starts it: a launcher of the owner may hold a key.
func TestNativeExecutableIsAProgramFileOrNothing(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const program, launcher = "\x7fELF\x02\x01\x01", "#!/bin/sh\nCODEX_HOME=~/.codex-work OPENAI_API_KEY=sk-1 exec codex \"$@\"\n"
	platform := runtime.GOOS + "-" + strings.Replace(runtime.GOARCH, "amd64", "x64", 1)
	npm := filepath.Join(root, "node_modules", "@openai", "codex-"+platform, "vendor", "some-target", "bin", "codex")
	files := map[string]string{
		filepath.Join(root, "node_modules", "@openai", "codex", "bin", "codex.js"): "#!/usr/bin/env node\n", npm: program,
		filepath.Join(root, "bin", "codex"): program, filepath.Join(root, "bin", "codex-work"): launcher, filepath.Join(root, "pnpm", "codex"): launcher,
		filepath.Join(root, "alone", "bin", "codex.js"): "#!/usr/bin/env node\n",
	}
	for path, content := range files {
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(content), 0o700)); err != nil {
			t.Fatal(err)
		}
	}
	for start, want := range map[string]string{
		filepath.Join(root, "node_modules", "@openai", "codex", "bin", "codex.js"): npm,
		filepath.Join(root, "bin", "codex"):                                        filepath.Join(root, "bin", "codex"),
		filepath.Join(root, "bin", "codex-work"):                                   "",
		filepath.Join(root, "pnpm", "codex"):                                       "",
		filepath.Join(root, "alone", "bin", "codex.js"):                            "",
		filepath.Join(root, "gone"):                                                "",
	} {
		if got := nativeExecutable(start); got != want {
			t.Errorf("the program of %s is %q, want %q", start, got, want)
		}
	}
}

type tailedError struct{ tail string }

func (tailedError) Error() string        { return "process exited with code 1" }
func (e tailedError) StderrTail() string { return e.tail }

func TestOnlyACollidingSandboxIsStartedAgain(t *testing.T) {
	t.Parallel()
	collided := tailedError{"Failed to create session: failed to enumerate unreadable glob paths under /p: /p/.codex: No such file or directory (os error 2)"}
	if !sandboxCollided(errors.Join(ports.ErrNotStarted, collided)) {
		t.Error("a collision is not recognised")
	}
	for name, err := range map[string]error{
		"a turn that reached the provider": collided,
		"another refusal":                  errors.Join(ports.ErrNotStarted, tailedError{"cannot enforce sandbox deny-read path"}),
		"no error":                         nil,
	} {
		if sandboxCollided(err) {
			t.Errorf("%s is started again", name)
		}
	}
}
