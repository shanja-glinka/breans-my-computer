package hostworker

import (
	"log/slog"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// settingsLauncher is codexLauncher whose launch result carries a worker profile's settings (IMPL-059 B8d2a).
type settingsLauncher struct {
	codexLauncher
	settings []byte
}

func (l settingsLauncher) Launch(args ws1.StartArgs, dir, home, journal string) (ports.InteractiveLaunch, error) {
	launch, err := l.codexLauncher.Launch(args, dir, home, journal)
	launch.ProfileSettings = l.settings
	return launch, err
}

// TestWorkSessionSpecCarriesProfileSettingsToStart: the settings of the launch result reach the spec that Start receives
// (IMPL-059 B8d2a); a launch without them, the personal path, leaves the spec without settings.
func TestWorkSessionSpecCarriesProfileSettingsToStart(t *testing.T) {
	t.Parallel()
	settings := []byte(`{"theme":"dark"}`)
	for _, tc := range []struct {
		name     string
		settings []byte
	}{{"profile", settings}, {"personal", nil}} {
		runtime, vault := &specRuntime{}, &countingVault{}
		m, err := NewWorkSessions(WorkSessionsConfig{
			Runtime: runtime, Launcher: settingsLauncher{settings: tc.settings}, Link: nilLink{}, Root: t.TempDir(), OwnLogin: true, InputTimeout: time.Minute, QuestionGrace: time.Second,
			Env:        []string{"PATH=/bin", "HOME=/Users/owner", "CODEX_HOME=/Users/owner/.codex"},
			Principals: []ports.PrincipalInfo{{ID: "laptop-codex", AuthMode: "cli_login", Executors: []string{"codex"}}}, Credentials: vault,
		}, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		args := ws1.StartArgs{SessionID: "s", Key: "a1b2c3d4e5f6a7b8", Executor: "codex", Task: "t", Profile: orch.WorkProfileRead}
		if reason := m.start(t.Context(), "laptop-codex", args); reason != "" {
			t.Fatalf("%s: start refused: %s", tc.name, reason)
		}
		if string(runtime.spec.ProfileSettings) != string(tc.settings) {
			t.Fatalf("%s: spec settings = %q, want %q", tc.name, runtime.spec.ProfileSettings, tc.settings)
		}
	}
}
