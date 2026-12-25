package claudecli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// managedHooksFile is a managed settings file that declares a hook.
const managedHooksFile = `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"true"}]}]}}`

// managedProbeRunner counts the processes a profile turn starts; it starts none itself.
type managedProbeRunner struct{ runs int }

func (*managedProbeRunner) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/cli/claude"}, nil
}

func (r *managedProbeRunner) Run(context.Context, ports.Process) ([]byte, error) {
	r.runs++
	return []byte(`{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"s"}`), nil
}

// managedFixture returns managed settings sources inside a fresh temp dir. Nothing exists there until a test
// writes it, so the sources are absent by default.
func managedFixture(t *testing.T) managedSettingsSources {
	t.Helper()
	dir := t.TempDir()
	return managedSettingsSources{File: filepath.Join(dir, "managed-settings.json"), Dir: filepath.Join(dir, "managed-settings.d")}
}

func writeManaged(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func profileRunTurn(t *testing.T) ports.Turn {
	t.Helper()
	return ports.Turn{Mode: ports.TurnStart, Tools: "none", ProfileRequired: true, Workdir: t.TempDir(), Home: t.TempDir(), Model: "m", UserPrompt: "original user"}
}

// A managed settings source that may run hooks refuses a profile turn as not started, before any process starts
// and before the profile file is written: the owner's hooks would otherwise run in another person's turn.
func TestManagedHooksRefuseAProfileTurnBeforeItStarts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(t *testing.T, src managedSettingsSources)
	}{
		{"file declares hooks", func(t *testing.T, src managedSettingsSources) {
			writeManaged(t, src.File, managedHooksFile)
		}},
		{"file declares an empty hooks object", func(t *testing.T, src managedSettingsSources) {
			writeManaged(t, src.File, `{"hooks":{}}`)
		}},
		{"file is not JSON", func(t *testing.T, src managedSettingsSources) {
			writeManaged(t, src.File, `{"hooks":`)
		}},
		{"file is not an object", func(t *testing.T, src managedSettingsSources) {
			writeManaged(t, src.File, `["hooks"]`)
		}},
		{"file is a directory", func(t *testing.T, src managedSettingsSources) {
			if err := os.MkdirAll(src.File, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{"file is unreadable", func(t *testing.T, src managedSettingsSources) {
			if os.Geteuid() == 0 {
				t.Skip("root reads a mode 000 file")
			}
			writeManaged(t, src.File, `{}`)
			if err := os.Chmod(src.File, 0); err != nil {
				t.Fatal(err)
			}
		}},
		{"drop-in declares hooks", func(t *testing.T, src managedSettingsSources) {
			writeManaged(t, filepath.Join(src.Dir, "10-hooks.json"), managedHooksFile)
		}},
		{"drop-in entry is not JSON", func(t *testing.T, src managedSettingsSources) {
			writeManaged(t, filepath.Join(src.Dir, "notes.txt"), "plain text")
		}},
		{"drop-in entry is a directory", func(t *testing.T, src managedSettingsSources) {
			if err := os.MkdirAll(filepath.Join(src.Dir, "nested"), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{"drop-in path is a file", func(t *testing.T, src managedSettingsSources) {
			writeManaged(t, src.Dir, `{}`)
		}},
		{"file is a top-level null", func(t *testing.T, src managedSettingsSources) {
			writeManaged(t, src.File, `null`)
		}},
		{"file enables a plugin without a hooks key", func(t *testing.T, src managedSettingsSources) {
			writeManaged(t, src.File, `{"enabledPlugins":{"hook-plugin@marketplace":true}}`)
		}},
		{"drop-in enables a plugin", func(t *testing.T, src managedSettingsSources) {
			writeManaged(t, filepath.Join(src.Dir, "20-plugins.json"), `{"enabledPlugins":{"hook-plugin@marketplace":true}}`)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := managedFixture(t)
			tc.setup(t, src)
			turn := profileRunTurn(t)
			runner := &managedProbeRunner{}
			_, err := New(Config{Bin: "claude", Runner: runner, managed: src}).Run(context.Background(), turn, nil)
			if !errors.Is(err, ports.ErrNotStarted) {
				t.Fatalf("error %v, want ErrNotStarted", err)
			}
			if runner.runs != 0 {
				t.Fatal("refused profile turn started a process")
			}
			if _, err := os.Stat(filepath.Join(turn.Workdir, ".breans-profile.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("refused profile turn wrote its profile file")
			}
		})
	}
}

// A managed settings source without hooks, or no managed source at all, lets the profile turn run.
func TestManagedSettingsWithoutHooksLetAProfileTurnRun(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(t *testing.T, src managedSettingsSources)
	}{
		{"absent", func(*testing.T, managedSettingsSources) {}},
		{"file without hooks", func(t *testing.T, src managedSettingsSources) {
			writeManaged(t, src.File, `{"permissions":{"deny":["Read(//etc/**)"]}}`)
		}},
		{"file with a null hooks value", func(t *testing.T, src managedSettingsSources) {
			writeManaged(t, src.File, `{"hooks":null}`)
		}},
		{"drop-in without hooks", func(t *testing.T, src managedSettingsSources) {
			writeManaged(t, filepath.Join(src.Dir, "10-env.json"), `{"env":{"TZ":"UTC"}}`)
		}},
		{"empty drop-in directory", func(t *testing.T, src managedSettingsSources) {
			if err := os.MkdirAll(src.Dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := managedFixture(t)
			tc.setup(t, src)
			turn := profileRunTurn(t)
			runner := &managedProbeRunner{}
			if _, err := New(Config{Bin: "claude", Runner: runner, managed: src}).Run(context.Background(), turn, nil); err != nil {
				t.Fatalf("profile turn refused: %v", err)
			}
			if runner.runs != 1 {
				t.Fatalf("profile turn started %d processes, want 1", runner.runs)
			}
		})
	}
}

// prepareProfile itself refuses managed hooks before it writes the profile file, so the check holds without an executor.
func TestPrepareProfileRefusesManagedHooksWithoutWritingTheProfile(t *testing.T) {
	t.Parallel()
	src := managedFixture(t)
	writeManaged(t, src.File, managedHooksFile)
	turn := profileRunTurn(t)
	cleanup, err := prepareProfile(t.Context(), &turn, src)
	if err == nil {
		cleanup()
		t.Fatal("managed hooks accepted by prepareProfile")
	}
	if _, statErr := os.Stat(filepath.Join(turn.Workdir, ".breans-profile.json")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("profile file written before the managed refusal")
	}
}

// The default locations are the macOS and Linux (WSL included) managed settings of Claude Code, and an executor
// without configured sources checks them.
func TestDefaultManagedSettingsLocations(t *testing.T) {
	t.Parallel()
	want := managedSettingsSources{File: "/etc/claude-code/managed-settings.json", Dir: "/etc/claude-code/managed-settings.d"}
	if runtime.GOOS == "darwin" {
		want = managedSettingsSources{File: "/Library/Application Support/ClaudeCode/managed-settings.json", Dir: "/Library/Application Support/ClaudeCode/managed-settings.d"}
	}
	if got := defaultManagedSettings(); got != want {
		t.Fatalf("managed settings %+v, want %+v", got, want)
	}
	if got := (&Executor{}).managedSources(); got != want {
		t.Fatalf("unconfigured executor checks %+v, want %+v", got, want)
	}
}

// The profile file of a turn that ran is still removed after the run, as before the managed check.
func TestManagedCheckKeepsTheProfileFileCleanup(t *testing.T) {
	t.Parallel()
	turn := profileRunTurn(t)
	runner := &managedProbeRunner{}
	if _, err := New(Config{Bin: "claude", Runner: runner, managed: managedFixture(t)}).Run(context.Background(), turn, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(turn.Workdir, ".breans-profile.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("profile file survived its turn")
	}
}
