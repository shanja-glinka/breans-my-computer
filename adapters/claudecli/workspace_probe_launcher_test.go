package claudecli

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

type probeResolveRunner struct {
	asked []string
	proc  ports.Process
}

func (r *probeResolveRunner) Resolve(name string) (ports.Binary, error) {
	r.asked = append(r.asked, name)
	return ports.Binary{Path: name, Digest: "digest"}, nil
}

func (r *probeResolveRunner) Run(_ context.Context, p ports.Process) ([]byte, error) {
	r.proc = p
	return nil, errors.New("stop the probe at the process boundary")
}

func TestWorkspaceProbeOfALauncherRunsClaudeInTheFixture(t *testing.T) {
	for bin, want := range map[string]string{
		"/owner/bin/claude-work":   "claude",
		"/owner/bin/claude-work-2": "claude",
		"/cli/claude":              "/cli/claude",
	} {
		const secret = "synthetic-owner-secret"
		runner := &probeResolveRunner{}
		executor := New(Config{Bin: bin, Runner: runner, OwnLogin: true, Env: []string{
			"PATH=/bin", "HOME=/owner", "CLAUDE_CONFIG_DIR=/owner/profile", "XDG_CONFIG_HOME=/owner/config",
			"ANTHROPIC_AUTH_TOKEN=" + secret, "ALL_PROXY=http://owner.invalid",
		}})
		root := t.TempDir()
		fixture := probeEnvironment{
			home: filepath.Join(root, "home"), endpoint: "http://127.0.0.1:9876",
			tmp: filepath.Join(root, "tmp"), keys: []string{"ANTHROPIC_API_KEY=synthetic-fixture-key"},
		}
		if _, err := executor.runWorkspaceProbe(t.Context(), orch.WorkspaceProfile{Folder: root, Mode: "write"}, filepath.Join(root, "settings.json"), fixture); err == nil {
			t.Fatalf("%s: the probe ignored the process failure", bin)
		}
		p := runner.proc
		if !slices.Equal(runner.asked, []string{want}) || len(p.Argv) == 0 || p.Argv[0] != want || !slices.Contains(p.Argv, "--bare") {
			t.Fatalf("%s: the process did not use the isolated CLI and --bare: %v / %v", bin, runner.asked, p.Argv)
		}
		env := map[string]string{}
		for _, entry := range p.Env {
			key, value, _ := strings.Cut(entry, "=")
			env[key] = value
			if strings.Contains(entry, "/owner") || strings.Contains(entry, secret) {
				t.Fatalf("owner environment reached the process: %s", key)
			}
		}
		if env["HOME"] != fixture.home ||
			env["CLAUDE_CONFIG_DIR"] != filepath.Join(env["HOME"], ".claude") ||
			env["ANTHROPIC_BASE_URL"] != fixture.endpoint || env["ANTHROPIC_API_KEY"] != "synthetic-fixture-key" {
			t.Fatal("the probe lacked its fixture home, configuration, local endpoint or synthetic key")
		}
	}
}
