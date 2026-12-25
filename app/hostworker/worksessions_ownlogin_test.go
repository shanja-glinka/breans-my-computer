package hostworker

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

type specRuntime struct {
	ports.WorkSessionRuntime
	spec ports.WorkSessionSpec
}

func (r *specRuntime) List(context.Context) ([]orch.LiveWorkSession, error) { return nil, nil }

func (r *specRuntime) Start(_ context.Context, s ports.WorkSessionSpec) error {
	r.spec = s
	return nil
}

type codexLauncher struct{}

func (codexLauncher) Launch(ws1.StartArgs, string, string, string) (ports.InteractiveLaunch, error) {
	return ports.InteractiveLaunch{Argv: []string{"/usr/bin/codex", "-s", "read-only"}, CredentialHomeEnv: "CODEX_HOME"}, nil
}

func (codexLauncher) PrivateFiles(string) []string { return nil }

// countingVault is a shared host's login store: every login folder request is counted.
type countingVault struct {
	home  string
	homes int
}

func (v *countingVault) Version(context.Context, string) (string, error) { return "v1", nil }
func (v *countingVault) Home(context.Context, string) (string, error) {
	v.homes++
	return v.home, nil
}

// TestOwnLoginSessionKeepsTheOwnersHomeAndConfig: on the owner's own
// computer a real session runs with the owner's HOME and provider config
// (their existing CLI login), never a login folder or a session home.
func TestOwnLoginSessionKeepsTheOwnersHomeAndConfig(t *testing.T) {
	t.Parallel()
	runtime, vault := &specRuntime{}, &countingVault{}
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: runtime, Launcher: codexLauncher{}, Link: nilLink{}, Root: t.TempDir(), OwnLogin: true, InputTimeout: time.Minute, QuestionGrace: time.Second,
		Env:        []string{"PATH=/bin", "HOME=/Users/owner", "CODEX_HOME=/Users/owner/.codex"},
		Principals: []ports.PrincipalInfo{{ID: "laptop-codex", AuthMode: "cli_login", Executors: []string{"codex"}}}, Credentials: vault,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	args := ws1.StartArgs{SessionID: "s", Key: "a1b2c3d4e5f6a7b8", Executor: "codex", Task: "t", Profile: orch.WorkProfileRead}
	if reason := m.start(t.Context(), "laptop-codex", args); reason != "" {
		t.Fatalf("start refused: %s", reason)
	}
	env := runtime.spec.Env
	if vault.homes != 0 || !slices.Contains(env, "HOME=/Users/owner") || !slices.Contains(env, "CODEX_HOME=/Users/owner/.codex") {
		t.Fatalf("env = %v, login folders = %d", env, vault.homes)
	}
	for _, kv := range env {
		if kv != "HOME=/Users/owner" && len(kv) > 5 && kv[:5] == "HOME=" {
			t.Fatalf("a session home replaced the owner's: %v", env)
		}
	}
}

type nilLink struct{}

func (nilLink) Dial(context.Context) (ports.TerminalConn, error) { return nil, context.Canceled }
