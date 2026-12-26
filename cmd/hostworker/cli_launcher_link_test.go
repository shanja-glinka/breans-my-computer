package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// A link named claude-work-2 to the claude-work launcher runs under its own name, because the launcher takes the profile from argv0
// (the shell's $0 modifier :t); a launcher name that leads to a plain CLI is refused.
func TestClaudeWorkLinkRunsUnderItsOwnName(t *testing.T) {
	dir := t.TempDir()
	launcher := filepath.Join(dir, "claude-work")
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\nprintf %s \"${0##*/}\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "claude-work-2")
	if err := os.Symlink(launcher, link); err != nil {
		t.Fatal(err)
	}
	plain := fakeClaude(t, t.TempDir(), ownerCLI)
	if err := os.Symlink(plain, filepath.Join(dir, "claude-work-3")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	runner := processRunner{cli: newCLIFallbacks()}
	bin, err := runner.Resolve("claude-work-2")
	if err != nil || bin.Path != link || !strings.HasPrefix(bin.Digest, "sha256:") {
		t.Fatalf("the link runs %q (%v), want its own name %q", bin.Path, err, link)
	}
	process := func() ports.Process {
		return ports.Process{Executable: bin, Argv: []string{bin.Path}, Env: []string{"PATH=/usr/bin:/bin"}}
	}
	p := process()
	cleanup, err := pinClaudeLauncher(&p)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	cmd := exec.CommandContext(t.Context(), p.Argv[0])
	cmd.Env = p.Env
	out, err := cmd.Output()
	if err != nil || string(out) != "claude-work-2" {
		t.Fatalf("launcher saw %q, want claude-work-2: %v", out, err)
	}
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\nprintf wrong"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err = runner.Run(t.Context(), process())
	if !errors.Is(err, ports.ErrNotStarted) || len(out) > 0 {
		t.Fatalf("modified launcher ran: %q, %v", out, err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(plain, link); err != nil {
		t.Fatal(err)
	}
	out, err = runner.Run(t.Context(), process())
	if !errors.Is(err, ports.ErrNotStarted) || len(out) > 0 {
		t.Fatalf("retargeted launcher ran: %q, %v", out, err)
	}
	_, err = runner.Resolve("claude-work-3")
	if err == nil || !strings.Contains(err.Error(), "selected profile launcher") {
		t.Fatalf("a launcher name that leads to a plain CLI is run: %v", err)
	}
}

func TestWorkspaceLauncherUsesCheckedClaudeInEveryWorkingDirectory(t *testing.T) {
	binDir := t.TempDir()
	launcher := filepath.Join(binDir, "claude-work")
	checked := filepath.Join(binDir, "claude")
	for path, script := range map[string]string{
		launcher: "#!/bin/sh\nexec claude \"$@\"\n",
		checked:  "#!/bin/sh\nprintf checked",
	} {
		if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+":/usr/bin:/bin")
	runner := processRunner{}
	bin, err := runner.Resolve(launcher)
	if err != nil {
		t.Fatal(err)
	}
	cli, err := runner.Resolve("claude")
	if err != nil {
		t.Fatal(err)
	}
	tempRoot := t.TempDir()
	t.Chdir(tempRoot)
	for _, root := range []string{filepath.Join(tempRoot, "with:colon"), "relative"} {
		if err := os.Mkdir(root, 0o700); err != nil {
			t.Fatal(err)
		}
		cwd := t.TempDir()
		if err := os.Mkdir(filepath.Join(cwd, "shadow"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, "shadow", "claude"), []byte("#!/bin/sh\nprintf unapproved"), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Run(filepath.Base(root), func(t *testing.T) {
			t.Setenv("TMPDIR", root)
			p := ports.Process{Executable: bin, WorkspaceCLI: cli, Argv: []string{bin.Path}, Env: []string{"PATH=shadow:" + binDir + ":/usr/bin:/bin"}}
			cleanup, err := pinClaudeLauncher(&p)
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			cmd := exec.CommandContext(t.Context(), p.Argv[0])
			cmd.Env, cmd.Dir = p.Env, cwd
			got, err := cmd.Output()
			if err != nil || string(got) != "checked" || !filepath.IsAbs(p.Argv[0]) {
				t.Fatalf("Claude in %s with TMPDIR=%q: %q, %v", cwd, root, got, err)
			}
		})
	}
}

func TestOrdinaryClaudeLauncherAliasPreservesCanonicalProfile(t *testing.T) {
	dir := t.TempDir()
	launcher := filepath.Join(dir, "claude-work")
	alias := filepath.Join(dir, "plain-alias")
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\nprintf %s \"${0##*/}\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(launcher, alias); err != nil {
		t.Fatal(err)
	}
	runner := processRunner{}
	bin, err := runner.Resolve(alias)
	if err != nil {
		t.Fatal(err)
	}
	p := ports.Process{Executable: bin, Argv: []string{bin.Path}, Env: []string{"PATH=/usr/bin:/bin"}}
	cleanup, err := pinClaudeLauncher(&p)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	cmd := exec.CommandContext(t.Context(), p.Argv[0])
	cmd.Env = p.Env
	out, err := cmd.Output()
	if err != nil || string(out) != "claude-work" {
		t.Fatalf("canonical launcher profile: %q, %v", out, err)
	}
}

// TestPinnedCodexPackageKeepsItsOwnParts guards the start of Codex: the copy finds the helper that lies beside the installed executable.
func TestPinnedCodexPackageKeepsItsOwnParts(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{
		"codex-package.json":       "{}",
		"bin/codex":                "#!/bin/sh\nat=\"$(dirname \"$0\")\"\n\"$at/codex-code-mode-host\"\n\"$at/../codex-path/rg\"\n",
		"bin/codex-code-mode-host": "#!/bin/sh\nprintf host,\n",
		"codex-path/rg":            "#!/bin/sh\nprintf rg\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	bin, err := processRunner{}.Resolve(filepath.Join(root, "bin", "codex"))
	if err != nil {
		t.Fatal(err)
	}
	p := ports.Process{Executable: bin, WorkspaceCLI: bin, Argv: []string{bin.Path}, Env: []string{"PATH=/usr/bin:/bin"}}
	cleanup, err := pinClaudeLauncher(&p)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), p.Argv[0])
	cmd.Env = p.Env
	out, err := cmd.Output()
	if err != nil || string(out) != "host,rg" || p.Argv[0] == bin.Path {
		t.Fatalf("pinned Codex package: %q, %v", out, err)
	}
	cleanup()
	if _, err := os.Stat(filepath.Join(root, "codex-path", "rg")); err != nil {
		t.Fatalf("cleanup reached the installed package: %v", err)
	}
}
