package hostworker

import (
	"errors"
	"path/filepath"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// versionLauncher is a launcher that names the CLI version it chose and checks the executable again before the start.
type versionLauncher struct {
	version string
	verify  func() (string, error)
}

func (l versionLauncher) Launch(args ws1.StartArgs, _, _, _ string) (ports.InteractiveLaunch, error) {
	return ports.InteractiveLaunch{Argv: []string{"/usr/bin/codex"}, Input: []byte(args.Task), CredentialHomeEnv: "CODEX_HOME", CLIVersion: l.version, Verify: l.verify}, nil
}

func (versionLauncher) PrivateFiles(home string) []string {
	return []string{filepath.Join(home, ".instructions")}
}

// D-181 review round 2: the version of a session is the one chosen together with its executable, read before the start; a version read
// afterwards (the program's own copy may have appeared meanwhile) never stands in for it. The check right before the start can only
// refuse the start or name a newer version of the same file.
func TestSessionKeepsTheVersionChosenWithItsLauncherAndCheckedBeforeTheStart(t *testing.T) {
	t.Parallel()
	args := ws1.StartArgs{SessionID: "s", Key: "a1b2c3d4e5f6a7b8", Executor: "codex", Profile: orch.WorkProfileRead}
	for name, tc := range map[string]struct {
		launcher versionLauncher
		want     string
		refused  string
	}{
		"the chosen version":        {versionLauncher{version: "0.169.0"}, "0.169.0", ""},
		"the version of the check":  {versionLauncher{version: "0.169.0", verify: func() (string, error) { return "0.170.0", nil }}, "0.170.0", ""},
		"a check that refuses":      {versionLauncher{version: "0.169.0", verify: func() (string, error) { return "", errors.New("changed") }}, "", "executor_unverified"},
		"no version chosen, a read": {versionLauncher{}, "0.100.0", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, runtime := startManager(t)
			m.cfg.Launcher = tc.launcher
			// The version read now belongs to another copy (the program's own copy appeared after the launch was chosen).
			m.cfg.VersionNow = func(string) string { return "0.100.0" }
			reason := m.start(t.Context(), "laptop-codex", args)
			if reason != tc.refused {
				t.Fatalf("start = %q, want %q", reason, tc.refused)
			}
			if tc.refused != "" {
				if len(runtime.spec.Argv) != 0 {
					t.Fatalf("a refused start reached the runtime: %+v", runtime.spec)
				}
				return
			}
			if k := m.key(args.Key); k == nil || k.CLIVersion != tc.want {
				t.Fatalf("session version = %+v, want %q", k, tc.want)
			}
		})
	}
}
