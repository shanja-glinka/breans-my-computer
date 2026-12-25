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

type promptLifecycleRuntime struct {
	specRuntime
	live   bool
	starts int
	fail   error
}

func (r *promptLifecycleRuntime) List(context.Context) ([]orch.LiveWorkSession, error) {
	if r.live {
		return []orch.LiveWorkSession{{Key: "a1b2c3d4e5f6a7b8", Alive: true}}, nil
	}
	return nil, nil
}

func (r *promptLifecycleRuntime) Start(_ context.Context, s ports.WorkSessionSpec) error {
	r.starts++
	if r.fail != nil {
		return r.fail
	}
	r.spec = s
	r.live = true
	return nil
}

func TestCodexPromptLostACKKeepsActiveFile(t *testing.T) {
	m, _ := startManager(t)
	r := &promptLifecycleRuntime{}
	m.cfg.Runtime = r
	m.cfg.Launcher = lifecyclePromptLauncher{}
	args := ws1.StartArgs{SessionID: "s", Key: "a1b2c3d4e5f6a7b8", Executor: "codex", Profile: orch.WorkProfileRead, SystemPrompt: "trusted application"}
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
	file := filepath.Join(m.sessionHome(args.Key), lifecyclePromptFile)
	b, err := os.ReadFile(file)
	if err != nil || string(b) != args.SystemPrompt {
		t.Fatalf("active payload changed: %v", err)
	}
	if reason := m.start(t.Context(), "laptop-codex", args); reason != "" {
		t.Fatal(reason)
	}
}

func TestCodexPromptRefusalsRemoveOnlyAttemptFile(t *testing.T) {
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
			r := &promptLifecycleRuntime{fail: tc.fail}
			m.cfg.Runtime = r
			m.cfg.OwnLogin = tc.own
			m.cfg.Launcher = lifecyclePromptLauncher{}
			if !tc.own {
				m.cfg.Credentials = &missingPromptVault{}
			}
			args := ws1.StartArgs{SessionID: "s", Key: "a1b2c3d4e5f6a7b8", Executor: "codex", Profile: orch.WorkProfileRead, SystemPrompt: "trusted application"}
			if reason := m.start(t.Context(), "laptop-codex", args); reason != tc.want {
				t.Fatalf("reason=%s", reason)
			}
			if _, err := os.Lstat(filepath.Join(m.sessionHome(args.Key), lifecyclePromptFile)); !os.IsNotExist(err) {
				t.Fatalf("attempt payload survived: %v", err)
			}
		})
	}
}

// TestCodexPromptDuplicateKeepsCurrentKeyPayloads: a start refused as a
// duplicate may still be read by the live pane of the key, so neither its
// token file nor its instruction file is removed.
func TestCodexPromptDuplicateKeepsCurrentKeyPayloads(t *testing.T) {
	m, _ := startManager(t)
	m.cfg.Runtime = &promptLifecycleRuntime{fail: ports.ErrWorkSessionExists}
	m.cfg.Launcher = lifecycleTokenPromptLauncher{}
	args := ws1.StartArgs{SessionID: "s", Key: "a1b2c3d4e5f6a7b8", Executor: "codex", Profile: orch.WorkProfileRead, SystemPrompt: "trusted application"}
	if reason := m.start(t.Context(), "laptop-codex", args); reason != "" {
		t.Fatalf("reason=%s", reason)
	}
	home := m.sessionHome(args.Key)
	for _, file := range []string{filepath.Join(home, lifecyclePromptFile), filepath.Join(home, lifecycleTokenFile)} {
		if _, err := os.Lstat(file); err != nil {
			t.Fatalf("payload of the live key removed: %v", err)
		}
	}
}

// TestCodexPromptStaleFileDoesNotBlockRelaunch: an instruction file left by
// an attempt that died before tmux started must not refuse a new start of the
// same key; the new attempt replaces it.
func TestCodexPromptStaleFileDoesNotBlockRelaunch(t *testing.T) {
	m, runtime := startManager(t)
	m.cfg.Launcher = lifecyclePromptLauncher{}
	args := ws1.StartArgs{SessionID: "s", Key: "a1b2c3d4e5f6a7b8", Executor: "codex", Profile: orch.WorkProfileRead, SystemPrompt: "trusted application"}
	home := m.sessionHome(args.Key)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, lifecyclePromptFile)
	if err := os.WriteFile(file, []byte("stale application"), 0o600); err != nil {
		t.Fatal(err)
	}
	if reason := m.start(t.Context(), "laptop-codex", args); reason != "" {
		t.Fatalf("stale payload refused the start: %s", reason)
	}
	if runtime.spec.Key != args.Key {
		t.Fatal("the process was not started")
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != args.SystemPrompt {
		t.Fatalf("payload is not the new attempt's: %v", err)
	}
}

type missingPromptVault struct{ countingVault }

func (*missingPromptVault) Version(context.Context, string) (string, error) {
	return "", errors.New("missing")
}

const (
	lifecyclePromptFile = ".breans-codex-system-prompt"
	lifecycleTokenFile  = ".breans-tool-token"
)

// lifecycleTokenPromptLauncher adds a private tool token to the prompt launch,
// as an interactive session with product tools does.
type lifecycleTokenPromptLauncher struct{ lifecyclePromptLauncher }

func (l lifecycleTokenPromptLauncher) Launch(a ws1.StartArgs, dir, home, journal string) (ports.InteractiveLaunch, error) {
	launch, err := l.lifecyclePromptLauncher.Launch(a, dir, home, journal)
	if err != nil {
		return ports.InteractiveLaunch{}, err
	}
	launch.ToolTokenFile = filepath.Join(home, lifecycleTokenFile)
	if err := os.WriteFile(launch.ToolTokenFile, []byte("token"), 0o600); err != nil {
		return ports.InteractiveLaunch{}, err
	}
	return launch, nil
}

type lifecyclePromptLauncher struct{}

func (lifecyclePromptLauncher) Launch(a ws1.StartArgs, _, home, _ string) (ports.InteractiveLaunch, error) {
	f, err := os.OpenFile(filepath.Join(home, lifecyclePromptFile), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return ports.InteractiveLaunch{}, err
	}
	_, err = f.WriteString(a.SystemPrompt)
	err = errors.Join(err, f.Close())
	if err != nil {
		return ports.InteractiveLaunch{}, err
	}
	return ports.InteractiveLaunch{Argv: []string{"/bin/codex"}, CredentialHomeEnv: "CODEX_HOME"}, nil
}

func (lifecyclePromptLauncher) PrivateFiles(home string) []string {
	return []string{filepath.Join(home, lifecyclePromptFile)}
}
