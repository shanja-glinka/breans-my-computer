package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/fakecli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// TestPersonalRuntimeOfTwoExecutorsKeepsEachCLIOnItsOwnPrincipal (IMPL-067 B7b): a computer that selects codex and claude
// keeps both CLIs, keyed by executor, so a run starts the CLI of its own executor, and one principal per executor that
// serves that executor alone; a third runtime is never kept.
func TestPersonalRuntimeOfTwoExecutorsKeepsEachCLIOnItsOwnPrincipal(t *testing.T) {
	for _, fake := range []bool{false, true} {
		cfg := personalConfig(t)
		cfg.PersonalExecutor, cfg.Fake = "codex,claude", fake
		codex, claude, third := fakecli.New("codex", 0), fakecli.New("claude", 0), fakecli.New("gemini", 0)
		executors := map[string]ports.CLIExecutor{"codex": codex, "claude": claude, "gemini": third}
		principals := []ports.PrincipalInfo{{ID: cfg.HostID + "-codex", Provider: "codex", Executors: []string{"codex"}}, {ID: cfg.HostID + "-claude", Provider: "claude", Executors: []string{"claude"}}, {ID: cfg.HostID + "-gemini", Executors: []string{"gemini"}}}
		homes := map[string]hostworker.PrincipalHome{cfg.HostID + "-codex": {}, cfg.HostID + "-claude": {}, cfg.HostID + "-gemini": {}}
		if fake {
			// A personal fake host starts from its one template principal of the first executor.
			principals = []ports.PrincipalInfo{{ID: fakePrincipalID(cfg), Provider: fakeProvider(cfg), AuthMode: "fake", Executors: []string{"codex", "claude"}}}
			homes = map[string]hostworker.PrincipalHome{fakePrincipalID(cfg): {OwnLogin: true}}
		}
		es, ps, hs, loginFiles := selectPersonalRuntime(cfg, executors, principals, homes)
		if len(es) != 2 || es["codex"] != ports.CLIExecutor(codex) || es["claude"] != ports.CLIExecutor(claude) || es["gemini"] != nil {
			t.Fatalf("fake=%v: kept runtimes %v", fake, es)
		}
		if len(ps) != 2 || len(hs) != 2 {
			t.Fatalf("fake=%v: principals %+v homes %v", fake, ps, hs)
		}
		for i, executor := range []string{"codex", "claude"} {
			p := ps[i]
			if p.ID != cfg.HostID+"-"+executor || p.Provider != executor || len(p.Executors) != 1 || p.Executors[0] != executor {
				t.Fatalf("fake=%v: principal of %s = %+v", fake, executor, p)
			}
			if _, ok := hs[p.ID]; !ok {
				t.Fatalf("fake=%v: no home for %s", fake, p.ID)
			}
			if len(loginFiles[p.ID]) == 0 {
				t.Fatalf("fake=%v: no login files for %s", fake, p.ID)
			}
		}
	}
}

// TestRequireOwnCLINeedsTheCLIOfEachSelectedExecutor: a computer of a set refuses to start while one of its CLIs is missing.
func TestRequireOwnCLINeedsTheCLIOfEachSelectedExecutor(t *testing.T) {
	cfg := personalConfig(t)
	cfg.PersonalExecutor, cfg.CodexBin, cfg.ClaudeBin = "codex,claude", "codex-bin", "claude-bin"
	if err := requireOwnCLI(cfg, resolveOnly{"codex-bin": true, "claude-bin": true}); err != nil {
		t.Fatalf("both CLIs present: %v", err)
	}
	err := requireOwnCLI(cfg, resolveOnly{"codex-bin": true})
	if err == nil || !strings.Contains(err.Error(), "claude") {
		t.Fatalf("a missing claude CLI: %v", err)
	}
}

// resolveOnly resolves the named binaries; running a process is unused.
type resolveOnly map[string]bool

func (r resolveOnly) Resolve(bin string) (ports.Binary, error) {
	if r[bin] {
		return ports.Binary{}, nil
	}
	return ports.Binary{}, errors.New("not found")
}

func (resolveOnly) Run(context.Context, ports.Process) ([]byte, error) {
	return nil, errors.New("unused")
}
