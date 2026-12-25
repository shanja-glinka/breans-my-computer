package hostworker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

const lifecycleCatalog = `{"models":[{"slug":"luna","display_name":"Luna","supported_reasoning_levels":[],"shell_type":"shell_command","visibility":"list","supported_in_api":true,"priority":0,"support_verbosity":false,"truncation_policy":{"mode":"bytes","limit":10000},"experimental_supported_tools":[],"use_responses_lite":false}]}`

const lifecycleCatalogDir = ".breans-codex-model-catalog"

type lifecycleCatalogLauncher struct {
	source string
}

type catalogLifecycleRuntime struct{ promptLifecycleRuntime }

func (r *catalogLifecycleRuntime) Stop(context.Context, string) error {
	r.live = false
	return nil
}

func (l lifecycleCatalogLauncher) Launch(a ws1.StartArgs, dir, home, journal string) (ports.InteractiveLaunch, error) {
	info, err := os.Stat(l.source)
	if err != nil || info.Mode().Perm() != 0o600 {
		return ports.InteractiveLaunch{}, errors.New("master not private")
	}
	data, err := os.ReadFile(l.source)
	if err != nil {
		return ports.InteractiveLaunch{}, err
	}
	parent := filepath.Join(home, lifecycleCatalogDir)
	if err := os.Mkdir(parent, 0o700); err != nil {
		return ports.InteractiveLaunch{}, err
	}
	if err := os.WriteFile(filepath.Join(parent, "catalog.json"), data, 0o600); err != nil {
		return ports.InteractiveLaunch{}, err
	}
	return (lifecyclePromptLauncher{}).Launch(a, dir, home, journal)
}

func (lifecycleCatalogLauncher) PrivateFiles(home string) []string {
	return []string{filepath.Join(home, lifecyclePromptFile), filepath.Join(home, lifecycleCatalogDir, "catalog.json"), filepath.Join(home, lifecycleCatalogDir)}
}

func catalogLauncher(t *testing.T) lifecycleCatalogLauncher {
	t.Helper()
	source := filepath.Join(t.TempDir(), "master.json")
	if err := os.WriteFile(source, []byte(lifecycleCatalog), 0o600); err != nil {
		t.Fatal(err)
	}
	return lifecycleCatalogLauncher{source: source}
}

func TestCatalogLostACKChecksLiveSessionBeforePrivateCopyAndStopCleans(t *testing.T) {
	m, _ := startManager(t)
	r := &catalogLifecycleRuntime{}
	m.cfg.Runtime = r
	l := catalogLauncher(t)
	m.cfg.Launcher = l
	args := ws1.StartArgs{SessionID: "s", Key: "a1b2c3d4e5f6a7b8", Executor: "codex", Model: "luna", Profile: orch.WorkProfileRead, SystemPrompt: "trusted application"}
	var wg sync.WaitGroup
	reasons := make(chan string, 2)
	for range 2 {
		wg.Go(func() { reasons <- m.start(t.Context(), "laptop-codex", args) })
	}
	wg.Wait()
	close(reasons)
	for reason := range reasons {
		if reason != "" {
			t.Fatalf("duplicate refused: %s", reason)
		}
	}
	if r.starts != 1 {
		t.Fatalf("starts=%d", r.starts)
	}
	file := filepath.Join(m.sessionHome(args.Key), lifecycleCatalogDir, "catalog.json")
	if err := os.Chmod(l.source, 0o644); err != nil {
		t.Fatal(err)
	}
	if reason := m.start(t.Context(), "laptop-codex", args); reason != "" {
		t.Fatalf("lost ACK revalidated/recreated catalog before checking live: %s", reason)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != lifecycleCatalog {
		t.Fatal("active catalog changed")
	}
	if err := m.stop(t.Context(), args.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Dir(file)); !os.IsNotExist(err) {
		t.Fatal("stop retained catalog parent")
	}
}

func TestCatalogRuntimeAndCredentialRefusalsRemoveOnlyOwnedPayloads(t *testing.T) {
	for _, tc := range []struct {
		name string
		own  bool
		fail error
		want string
	}{
		{"credential missing", false, nil, "credential_missing"},
		{"runtime failure", true, errors.New("refused"), "start_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := startManager(t)
			m.cfg.Runtime = &promptLifecycleRuntime{fail: tc.fail}
			m.cfg.OwnLogin = tc.own
			m.cfg.Launcher = catalogLauncher(t)
			if !tc.own {
				m.cfg.Credentials = &missingPromptVault{}
			}
			args := ws1.StartArgs{SessionID: "s", Key: "a1b2c3d4e5f6a7b8", Executor: "codex", Model: "luna", Profile: orch.WorkProfileRead, SystemPrompt: "trusted application"}
			if reason := m.start(t.Context(), "laptop-codex", args); reason != tc.want {
				t.Fatalf("reason=%s", reason)
			}
			for _, file := range m.cfg.Launcher.PrivateFiles(m.sessionHome(args.Key)) {
				if _, err := os.Lstat(file); !os.IsNotExist(err) {
					t.Fatalf("attempt payload survived: %v", err)
				}
			}
		})
	}
}

// TestCatalogStaleReservedPayloadDoesNotBlockRelaunch: a catalog directory
// left by an attempt that died before tmux started must not refuse a new start
// of the same key; the exclusive catalog directory is recreated for it.
func TestCatalogStaleReservedPayloadDoesNotBlockRelaunch(t *testing.T) {
	t.Parallel()
	m, runtime := startManager(t)
	m.cfg.Launcher = catalogLauncher(t)
	args := ws1.StartArgs{SessionID: "s", Key: "a1b2c3d4e5f6a7b8", Executor: "codex", Model: "luna", Profile: orch.WorkProfileRead, SystemPrompt: "trusted application"}
	parent := filepath.Join(m.sessionHome(args.Key), lifecycleCatalogDir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "catalog.json"), []byte("stale catalog"), 0o600); err != nil {
		t.Fatal(err)
	}
	if reason := m.start(t.Context(), "laptop-codex", args); reason != "" {
		t.Fatalf("stale payload refused the start: %s", reason)
	}
	if runtime.spec.Key != args.Key {
		t.Fatal("the process was not started")
	}
	if data, err := os.ReadFile(filepath.Join(parent, "catalog.json")); err != nil || string(data) != lifecycleCatalog {
		t.Fatalf("catalog is not the new attempt's: %v", err)
	}
}
