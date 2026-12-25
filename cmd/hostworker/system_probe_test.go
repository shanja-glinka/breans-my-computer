package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/agentlauncher"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
)

type probeRunner struct {
	systemFakeRunner
	calls int
}

func (r *probeRunner) Run(context.Context, ports.Process) ([]byte, error) {
	r.calls++
	return nil, errors.New("fresh version probe")
}

func TestSystemVersionsProbeOnlyChangedBinaries(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"claude", "codex"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), name)
			if err := os.WriteFile(path, []byte("first"), 0o700); err != nil {
				t.Fatal(err)
			}
			_, iso := systemTestSessions(t)
			r := processRunner{isolation: iso}
			file, err := r.Resolve(path)
			if err != nil {
				t.Fatal(err)
			}
			rec := &probeRunner{}
			caps := ports.Capabilities{Executor: name, BinaryDigest: file.Digest, CLIVersion: clisupport.CodexChecked, Features: []string{"test"}}
			execs := map[string]ports.CLIExecutor{name: codexcli.New(codexcli.Config{Bin: path, Runner: rec, Isolated: true})}
			if name == "claude" {
				caps.CLIVersion = clisupport.ClaudeChecked
				execs[name] = claudecli.New(claudecli.Config{Bin: path, Runner: rec})
			}
			b := systemCLIs{codex: path, claude: path, verified: map[string]ports.Capabilities{name: caps}}
			base := execs[name]
			b.reuseSystemVersions(execs, processRunner{})
			if execs[name] != base {
				t.Fatal("wrapped non-isolated executor")
			}
			b.reuseSystemVersions(execs, r)
			for range 2 {
				got, err := execs[name].Probe(t.Context())
				if err != nil || got.BinaryDigest != file.Digest || got.Features[0] != "test" || rec.calls != 0 {
					t.Fatalf("unexpected probe: %+v, %v, calls %d", got, err, rec.calls)
				}
				got.Features[0] = "changed"
			}
			if err := os.WriteFile(path, []byte("other"), 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := execs[name].Probe(t.Context()); err == nil || rec.calls != 1 {
				t.Fatalf("changed file did not require a new version check: %v, calls %d", err, rec.calls)
			}
		})
	}
}

func TestClaudeSpecCannotAuthorizeChangedContentAtSpawn(t *testing.T) {
	t.Parallel()
	_, iso := systemTestSessions(t)
	r := processRunner{isolation: iso}
	path := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(path, []byte("first"), 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := r.Resolve(path)
	if err != nil {
		t.Fatal(err)
	}
	b := systemCLIs{claude: file.Path, verified: map[string]ports.Capabilities{"claude": {Executor: "claude", BinaryDigest: file.Digest, CLIVersion: clisupport.ClaudeChecked}}}
	b.rememberClaude(r)
	approved, ok := b.claudeCandidate()
	if !ok || approved != file {
		t.Fatal("expected pinned candidate")
	}
	if err := os.WriteFile(file.Path, []byte("other"), 0o700); err != nil {
		t.Fatal(err)
	}
	stamp := b.claudeInfo.ModTime()
	if err := os.Chtimes(file.Path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	_, err = r.Start(t.Context(), ports.Process{Argv: []string{file.Path}, Executable: approved, LoginBind: "claude", LauncherTurn: agentlauncher.NewTurnID()})
	if !errors.Is(err, ports.ErrNotStarted) || !strings.Contains(err.Error(), "isolated Claude executable changed") {
		t.Fatalf("spawn verdict %v", err)
	}
}

func BenchmarkClaudeSelectionAndSpawnCheck(b *testing.B) {
	const size = 64 << 20
	path := filepath.Join(b.TempDir(), "claude")
	if err := os.WriteFile(path, make([]byte, size), 0o700); err != nil {
		b.Fatal(err)
	}
	r := processRunner{isolation: agentlauncher.New(agentlauncher.Config{})}
	file, err := r.Resolve(path)
	if err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		reuse bool
	}{{"full-selection", false}, {"startup-selection", true}} {
		b.Run(tc.name, func(b *testing.B) {
			bins := systemCLIs{claude: file.Path, verified: map[string]ports.Capabilities{"claude": {Executor: "claude", BinaryDigest: file.Digest, CLIVersion: clisupport.ClaudeChecked}}}
			if tc.reuse {
				bins.rememberClaude(r)
			}
			for b.Loop() {
				candidate, err := bins.binary(b.Context(), "claude", r, nil)
				if err != nil {
					b.Fatal(err)
				}
				if actual, err := r.Resolve(candidate.Path); err != nil || actual != candidate {
					b.Fatal("digest mismatch")
				}
			}
		})
	}
}
