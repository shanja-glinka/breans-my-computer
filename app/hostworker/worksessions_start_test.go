package hostworker

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// taskEchoLauncher types the task as the first input, as the real launcher
// does for a CLI without an instructions file.
type taskEchoLauncher struct{}

func (taskEchoLauncher) Launch(args ws1.StartArgs, _, _, _ string) (ports.InteractiveLaunch, error) {
	return ports.InteractiveLaunch{Argv: []string{"/usr/bin/codex"}, Input: []byte(args.Task), CredentialHomeEnv: "CODEX_HOME"}, nil
}

// PrivateFiles names one instructions file of the session home.
func (taskEchoLauncher) PrivateFiles(home string) []string {
	return []string{filepath.Join(home, ".instructions")}
}

// stopRuntime stops every session.
type stopRuntime struct{ specRuntime }

func (*stopRuntime) Stop(context.Context, string) error { return nil }

// TestStopRemovesInstructionsByPathAfterARestart: a session's instructions
// file in its home is removed on stop by its path, so a host worker that
// restarted (and remembers nothing of the start) removes it too.
func TestStopRemovesInstructionsByPathAfterARestart(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	key := "a1b2c3d4e5f6a7b9"
	home := filepath.Join(root, "sessions", key, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(home, ".instructions")
	if err := os.WriteFile(file, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: &stopRuntime{}, Launcher: taskEchoLauncher{}, Link: nilLink{}, Root: root, InputTimeout: time.Minute, QuestionGrace: time.Second,
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.stop(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("the instructions file survived the stop: %v", err)
	}
}

func startManager(t *testing.T) (*WorkSessions, *specRuntime) {
	t.Helper()
	runtime := &specRuntime{}
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: runtime, Launcher: taskEchoLauncher{}, Link: nilLink{}, Root: t.TempDir(), OwnLogin: true, InputTimeout: time.Minute, QuestionGrace: time.Second,
		Env:        []string{"PATH=/bin", "HOME=/Users/owner", "CODEX_HOME=/Users/owner/.codex"},
		Principals: []ports.PrincipalInfo{{ID: "laptop-codex", AuthMode: "cli_login", Executors: []string{"codex"}}}, Credentials: &countingVault{home: t.TempDir()},
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return m, runtime
}

// TestStartWithoutTaskOpensTheSession: an opened session has no task; the
// host starts the process and types nothing into it.
func TestStartWithoutTaskOpensTheSession(t *testing.T) {
	t.Parallel()
	m, runtime := startManager(t)
	args := ws1.StartArgs{SessionID: "s", Key: "a1b2c3d4e5f6a7b8", Executor: "codex", Profile: orch.WorkProfileRead}
	if reason := m.start(t.Context(), "laptop-codex", args); reason != "" {
		t.Fatalf("start refused: %s", reason)
	}
	if runtime.spec.Key != args.Key || len(runtime.spec.Argv) == 0 {
		t.Fatalf("the process was not started: %+v", runtime.spec)
	}
	if len(runtime.spec.Input) != 0 {
		t.Fatalf("an opened session must start without typed input, got %q", runtime.spec.Input)
	}
}

// TestStartKeepsTheTaskBoundsAndShape: the empty task is allowed, an over-long
// one and a malformed request are still refused before anything is started.
func TestStartKeepsTheTaskBoundsAndShape(t *testing.T) {
	t.Parallel()
	valid := ws1.StartArgs{SessionID: "s", Key: "a1b2c3d4e5f6a7b8", Executor: "codex", Profile: orch.WorkProfileRead}
	for name, tc := range map[string]struct {
		mutate func(*ws1.StartArgs)
		want   string
	}{
		"task at the bound":   {func(a *ws1.StartArgs) { a.Task = strings.Repeat("я", orch.MaxWorkTaskRunes) }, ""},
		"task over the bound": {func(a *ws1.StartArgs) { a.Task = strings.Repeat("я", orch.MaxWorkTaskRunes+1) }, "invalid_args"},
		// R5-02: the two limits are checked apart; a task is never allowed the room of the context.
		"task over its own bound with no context": {func(a *ws1.StartArgs) { a.Task = strings.Repeat("я", orch.MaxWorkTaskRunes+orch.MaxWorkContextRunes) }, "invalid_args"},
		"context at the bound": {func(a *ws1.StartArgs) {
			a.Task, a.Context = strings.Repeat("я", orch.MaxWorkTaskRunes), strings.Repeat("я", orch.MaxWorkContextRunes)
		}, ""},
		"computer with a context": {func(a *ws1.StartArgs) { a.Computer, a.Context = true, "memory" }, "computer_session_denied"},
		"context over the bound":  {func(a *ws1.StartArgs) { a.Context = strings.Repeat("я", orch.MaxWorkContextRunes+1) }, "invalid_args"},
		"no session id":           {func(a *ws1.StartArgs) { a.SessionID = "" }, "invalid_args"},
		"bad key":                 {func(a *ws1.StartArgs) { a.Key = "short" }, "invalid_args"},
		"bad profile":             {func(a *ws1.StartArgs) { a.Profile = "root" }, "invalid_args"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, runtime := startManager(t)
			args := valid
			tc.mutate(&args)
			if got := m.start(t.Context(), "laptop-codex", args); got != tc.want {
				t.Fatalf("start = %q, want %q", got, tc.want)
			}
			if tc.want != "" && runtime.spec.Key != "" {
				t.Fatalf("a refused request started a process: %+v", runtime.spec)
			}
		})
	}
}
