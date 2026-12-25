package hostworker

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// rootMCPLauncher is an isolated launcher for the host tests (IMPL-059 D18): its launch delivers the product declaration in
// the root-written profile folder, so the host writes nothing with the token into the session home.
type rootMCPLauncher struct {
	profileLauncher
	seen ws1.StartArgs
}

func (l *rootMCPLauncher) RootDeliversMCP() bool { return true }

func (l *rootMCPLauncher) Launch(args ws1.StartArgs, _, _, _ string) (ports.InteractiveLaunch, error) {
	l.seen = args
	return ports.InteractiveLaunch{
		Argv: []string{"/usr/bin/claude", "--plain"}, CredentialHomeEnv: "CLAUDE_CONFIG_DIR",
		ProfileSettings: []byte(`{"permissions":{"allow":[]}}`), ProfileMCP: []byte(`{"mcpServers":{"breans":{}}}`),
	}, nil
}

// TestRootDeliveredClaudeSessionAdmittedWhenToolSetupFails: the product listener cannot be set up (no work tools), so the start
// falls back to the manual CLI. On an isolated host that start is still admitted with its root profile (IMPL-059 D18).
func TestRootDeliveredClaudeSessionAdmittedWhenToolSetupFails(t *testing.T) {
	t.Parallel()
	launcher := &rootMCPLauncher{}
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: &orderedRuntime{log: &eventLog{}}, Launcher: launcher, Link: nilLink{}, Root: t.TempDir(), OwnLogin: true, InputTimeout: time.Minute, QuestionGrace: time.Second,
		Env:        []string{"PATH=/bin"},
		Principals: []ports.PrincipalInfo{{ID: "laptop", AuthMode: "cli_login", Executors: []string{"claude"}}},
		ToolLink:   stubToolLink{},
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if reason := m.start(t.Context(), "laptop", profileStartArgs("claude", orch.WorkProfileWrite, nil)); reason != "" {
		t.Fatalf("start refused without product tools: %s", reason)
	}
	if launcher.seen.ProductMCPAddress != "" {
		t.Fatalf("a start without a listener carries an address %q", launcher.seen.ProductMCPAddress)
	}
}

// TestRootDeliveredClaudeSessionWritesNoProductFileInTheHome: a Claude session on a shared host (the launcher delivers the
// product declaration) starts with its listener address and writes no .breans-work-mcp.json, and no product file, into its home.
func TestRootDeliveredClaudeSessionWritesNoProductFileInTheHome(t *testing.T) {
	t.Parallel()
	tools := &workerTools{log: &eventLog{}}
	launcher := &rootMCPLauncher{}
	root := t.TempDir()
	m, err := NewWorkSessions(WorkSessionsConfig{
		Runtime: &orderedRuntime{log: &eventLog{}}, Launcher: launcher, Link: nilLink{}, Root: root, OwnLogin: true, InputTimeout: time.Minute, QuestionGrace: time.Second,
		Env:        []string{"PATH=/bin"},
		Principals: []ports.PrincipalInfo{{ID: "laptop", AuthMode: "cli_login", Executors: []string{"claude"}}},
		WorkTools:  tools, ToolLink: stubToolLink{},
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if reason := m.start(t.Context(), "laptop", profileStartArgs("claude", orch.WorkProfileWrite, nil)); reason != "" {
		t.Fatalf("start refused: %s", reason)
	}
	if launcher.seen.ProductMCPFile != "" || launcher.seen.ProductMCPAddress == "" || launcher.seen.ProductMCPToken == "" {
		t.Fatalf("launch args = file %q address %q; want no file and a listener", launcher.seen.ProductMCPFile, launcher.seen.ProductMCPAddress)
	}
	home := filepath.Join(root, "sessions", "a1b2c3d4e5f6a7b8", "home")
	for _, name := range []string{".breans-work-mcp.json"} {
		if _, err := os.Stat(filepath.Join(home, name)); !os.IsNotExist(err) {
			t.Fatalf("%s written into the session home of an isolated session: %v", name, err)
		}
	}
}
