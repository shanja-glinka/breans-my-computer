package main

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

func TestOnlyAPersonalComputerGetsTheWorkFolderSupport(t *testing.T) {
	t.Parallel()
	logger := slog.New(slog.DiscardHandler)
	state := t.TempDir()
	if host := newWorkHost(config.HostWorkerConfig{}, state, "", logger); host != nil {
		t.Fatal("a shared host got the work folder support")
	}
	if host := newWorkHost(config.HostWorkerConfig{Fake: true}, state, "", logger); host != nil {
		t.Fatal("a shared fake host got the work folder support")
	}
	if host := newWorkHost(config.HostWorkerConfig{PersonalKeyRoot: "/k", Fake: true}, state, "", logger); host == nil {
		t.Fatal("a personal fake host got no work folder support: no work could run on a dev stand")
	}
	core := filepath.Join(t.TempDir(), "workcore")
	settings := config.WorkHostConfig{Home: t.TempDir(), CodexHome: filepath.Join(t.TempDir(), "codex-home")}
	host := newWorkHostFrom(settings, state, core, "", logger)
	if host == nil || host.Source == nil {
		t.Fatalf("a personal computer got no work folder support: %+v", host)
	}
	if !slices.Contains(host.DenyPaths, core) || !slices.Contains(host.Rules.Forbidden, core) || !slices.Contains(host.Rules.Forbidden, state) {
		t.Fatalf("the work core directory and the host state must be closed to the tools and to any folder: %+v", host)
	}
	if host.Rules.UID != os.Getuid() || host.ProbeRoot == "" {
		t.Fatalf("rules %+v", host.Rules)
	}
}

func TestTheCLIHomesComeFromTheConfigAndAreDeniedToTheTools(t *testing.T) {
	t.Parallel()
	logger := slog.New(slog.DiscardHandler)
	home := t.TempDir()
	settings := config.WorkHostConfig{Home: home, CodexHome: filepath.Join(home, "elsewhere", "codex"), ClaudeConfigDir: filepath.Join(home, "elsewhere", "claude")}
	host := newWorkHostFrom(settings, t.TempDir(), "", "", logger)
	for _, want := range []string{settings.CodexHome, settings.ClaudeConfigDir, filepath.Join(home, ".ssh")} {
		if !slices.Contains(host.DenyPaths, want) {
			t.Errorf("%s is not denied: %v", want, host.DenyPaths)
		}
	}
	defaults := newWorkHostFrom(config.WorkHostConfig{Home: home}, t.TempDir(), "", "", logger)
	for _, want := range []string{filepath.Join(home, ".codex"), filepath.Join(home, ".claude")} {
		if !slices.Contains(defaults.DenyPaths, want) {
			t.Errorf("the default %s is not denied: %v", want, defaults.DenyPaths)
		}
	}
}

func TestNVMNodeToolchainRootIncludesOnlyTheActiveVersion(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, ".nvm", "versions", "node", "v24.22.0")
	node := filepath.Join(root, "bin", "node")
	writeTestExecutable(t, node)

	if got := nvmNodeToolchainRoot(node, home); got != root {
		t.Fatalf("NVM root = %q, want exact active version root %q", got, root)
	}
	roots := toolchainRootsFor("darwin", node, home)
	if len(roots) == 0 || roots[0] != root {
		t.Fatalf("toolchain roots = %v, want active Node root first", roots)
	}
	if slices.Contains(roots, home) || slices.Contains(roots, filepath.Join(home, ".nvm")) || slices.Contains(roots, filepath.Join(home, ".nvm", "versions")) {
		t.Fatalf("toolchain roots expose a broader home or NVM directory: %v", roots)
	}

	profile := orch.WorkspaceProfile{Mode: "write", Folder: t.TempDir(), Session: t.TempDir(), ReadRoots: roots}
	if err := profile.Validate(); err != nil {
		t.Fatalf("profile with exact Node root is invalid: %v", err)
	}
	if !slices.Contains(strings.Split(profile.ToolPath(), string(os.PathListSeparator)), filepath.Join(root, "bin")) {
		t.Fatalf("tool PATH %q omits the active Node bin directory", profile.ToolPath())
	}
	if got := toolchainRootsFor("darwin", "", home); slices.Contains(got, filepath.Join(home, ".nvm")) || slices.Contains(got, home) {
		t.Fatalf("missing Node path exposed the home: %v", got)
	}
}

func TestNVMNodeToolchainRootRejectsUnknownMalformedAndEscapingPaths(t *testing.T) {
	t.Parallel()
	t.Run("missing node", func(t *testing.T) {
		home := t.TempDir()
		if got := nvmNodeToolchainRoot("", home); got != "" {
			t.Fatalf("missing Node got root %q", got)
		}
	})
	t.Run("outside NVM", func(t *testing.T) {
		home, outside := t.TempDir(), t.TempDir()
		if err := os.MkdirAll(filepath.Join(home, ".nvm", "versions", "node"), 0o700); err != nil {
			t.Fatal(err)
		}
		node := filepath.Join(outside, "bin", "node")
		writeTestExecutable(t, node)
		if got := nvmNodeToolchainRoot(node, home); got != "" {
			t.Fatalf("outside executable got root %q", got)
		}
	})
	t.Run("malformed version", func(t *testing.T) {
		home := t.TempDir()
		node := filepath.Join(home, ".nvm", "versions", "node", "v24.22.0-beta", "bin", "node")
		writeTestExecutable(t, node)
		if got := nvmNodeToolchainRoot(node, home); got != "" {
			t.Fatalf("malformed version got root %q", got)
		}
	})
	t.Run("executable symlink escape", func(t *testing.T) {
		home, outside := t.TempDir(), t.TempDir()
		node := filepath.Join(home, ".nvm", "versions", "node", "v24.22.0", "bin", "node")
		outsideNode := filepath.Join(outside, "bin", "node")
		writeTestExecutable(t, outsideNode)
		if err := os.MkdirAll(filepath.Dir(node), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideNode, node); err != nil {
			t.Fatal(err)
		}
		if got := nvmNodeToolchainRoot(node, home); got != "" {
			t.Fatalf("escaping executable symlink got root %q", got)
		}
	})
	t.Run("NVM tree symlink escape", func(t *testing.T) {
		home, outside := t.TempDir(), t.TempDir()
		outsideVersions := filepath.Join(outside, "versions")
		node := filepath.Join(outsideVersions, "node", "v24.22.0", "bin", "node")
		writeTestExecutable(t, node)
		if err := os.MkdirAll(filepath.Join(home, ".nvm"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideVersions, filepath.Join(home, ".nvm", "versions")); err != nil {
			t.Fatal(err)
		}
		if got := nvmNodeToolchainRoot(node, home); got != "" {
			t.Fatalf("escaping NVM tree symlink got root %q", got)
		}
	})
}

func writeTestExecutable(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("test executable"), 0o700); err != nil {
		t.Fatal(err)
	}
}

// TestNoWorkFolderMayTouchTheInstalledProgram (IMPL-067 B5c, Sol r2 Assignment): the home directory of the installed program, here a
// non-standard one inside the owner's home that no rule of the home covers, is closed to work folders: its root, a version
// directory, the current link and a link to it are refused, so no turn gets write access to the programs the worker runs.
func TestNoWorkFolderMayTouchTheInstalledProgram(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(home, "BreansPersonal")
	version := filepath.Join(program, "versions", "0123456789ab-5")
	projects := filepath.Join(home, "Projects")
	for _, dir := range []string{version, filepath.Join(program, "computer"), projects} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join("versions", "0123456789ab-5"), filepath.Join(program, "current")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(program, filepath.Join(home, "program-link")); err != nil {
		t.Fatal(err)
	}
	host := newWorkHostFrom(config.WorkHostConfig{Home: home}, filepath.Join(program, "computer", "state"), "", program, slog.New(slog.DiscardHandler))
	if !slices.Contains(host.Rules.Forbidden, program) {
		t.Fatalf("the program's home is not forbidden: %v", host.Rules.Forbidden)
	}
	host.Rules.SystemRoots = []string{"/etc"}
	if orch.InSystemTmp(home) {
		t.Skip("the temporary directory of this machine is the system one; every folder in it is refused for that reason")
	}
	if _, err := host.Rules.Check(projects); err != nil {
		t.Fatalf("a folder beside the program is refused: %v", err)
	}
	for what, folder := range map[string]string{
		"the program's home":   program,
		"a version directory":  version,
		"the current link":     filepath.Join(program, "current"),
		"a link to the home":   filepath.Join(home, "program-link"),
		"the home's directory": filepath.Join(program, "versions"),
	} {
		if _, err := host.Rules.Check(folder); !errors.Is(err, hostworker.ErrWorkFolder) {
			t.Errorf("%s: %v, want ErrWorkFolder", what, err)
		}
	}
	if _, err := host.Rules.Check(version); err == nil || !strings.Contains(err.Error(), "overlaps a directory of the host") {
		t.Fatalf("a version directory: %v; want the host's own directory as the reason", err)
	}
}
