package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
)

type managedRunner struct {
	processRunner
	version string
	calls   int
}

func (r *managedRunner) Run(_ context.Context, p ports.Process) ([]byte, error) {
	r.calls++
	if len(p.Argv) != 2 || p.Argv[1] != "--version" {
		return nil, fmt.Errorf("unexpected command %v", p.Argv)
	}
	return []byte(r.version), nil
}

func TestManagedProbeReusesOnlyVersionAndRechecksContentAndLogin(t *testing.T) {
	for _, name := range []string{"codex", "claude"} {
		t.Run(name, func(t *testing.T) {
			// A managed copy uses the canonical installation path. macOS can alias the temp root.
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, []byte("first"), 0o700); err != nil {
				t.Fatal(err)
			}
			r := &managedRunner{version: "codex-cli " + clisupport.CodexChecked}
			loginFile := "auth.json"
			var exec ports.CLIExecutor = codexcli.New(codexcli.Config{Bin: path, Runner: r, OwnLogin: true, ManagedVersion: clisupport.CodexChecked, Env: []string{"CODEX_HOME=" + dir}})
			if name == "claude" {
				loginFile = ".credentials.json"
				r.version = clisupport.ClaudeChecked + " (Claude Code)"
				exec = claudecli.New(claudecli.Config{Bin: path, Runner: r, OwnLogin: true, ManagedVersion: clisupport.ClaudeChecked, Env: []string{"CLAUDE_CONFIG_DIR=" + dir}})
			}
			first, err := exec.Probe(t.Context())
			if err != nil || first.Login == ports.LoginPresent || first.Blocked != "" || r.calls != 1 {
				t.Fatalf("first: %+v %v", first, err)
			}
			if err := os.WriteFile(filepath.Join(dir, loginFile), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			fresh, err := exec.Probe(t.Context())
			if err != nil || fresh.Login != ports.LoginPresent || fresh.BinaryDigest != first.BinaryDigest || r.calls != 1 {
				t.Fatalf("fresh: %+v calls %d %v", fresh, r.calls, err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := exec.Probe(ctx); err == nil {
				t.Fatal("cancelled probe reused")
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("other"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
			r.version = "unsupported"
			changed, err := exec.Probe(t.Context())
			if err != nil || changed.Blocked == "" || changed.BinaryDigest == first.BinaryDigest || r.calls != 2 {
				t.Fatalf("changed: %+v calls %d %v", changed, r.calls, err)
			}
		})
	}
}

func TestUnmanagedProgramsKeepProbingVersions(t *testing.T) {
	for _, name := range []string{"codex", "claude"} {
		dir := t.TempDir()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("fixture"), 0o700); err != nil {
			t.Fatal(err)
		}
		r := &managedRunner{version: "codex-cli " + clisupport.CodexChecked}
		var exec ports.CLIExecutor = codexcli.New(codexcli.Config{Bin: path, Runner: r, OwnLogin: true})
		if name == "claude" {
			r.version = clisupport.ClaudeChecked + " (Claude Code)"
			exec = claudecli.New(claudecli.Config{Bin: path, Runner: r, OwnLogin: true})
		}
		for range 2 {
			if _, err := exec.Probe(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if r.calls != 2 {
			t.Fatalf("unmanaged %s skipped a probe", name)
		}
	}
}
