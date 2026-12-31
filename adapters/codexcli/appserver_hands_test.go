package codexcli

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexappserver"
)

type appServerHandsProofRunner struct{ t *testing.T }

// Start rejects any untracked launch by the proof.
func (appServerHandsProofRunner) Start(context.Context, ports.Process) (ports.Session, error) {
	return nil, ports.ErrNotStarted
}

// StartTracked runs the proof with the same process-tree tracking as a hands session.
func (r appServerHandsProofRunner) StartTracked(ctx context.Context, p ports.Process, files []*os.File) (ports.Session, error) {
	session, err := processhost.StartWithFiles(ctx, processhost.Config{
		Command: p.Argv, Grace: p.Grace, MaxOutput: p.MaxOutput, MaxLine: p.MaxLineBytes,
		Env: p.Env, Dir: p.Dir, TrackTree: true,
	}, files)
	if err != nil {
		return nil, err
	}
	lines := make(chan string)
	go func() {
		defer close(lines)
		for line := range session.Lines() {
			if !json.Valid([]byte(line)) {
				r.t.Logf("isolated Codex diagnostic: %.512s", line)
			}
			lines <- line
		}
	}()
	return &appServerHandsProofSession{Session: session, lines: lines}, nil
}

type appServerHandsProofSession struct {
	*processhost.Session
	lines <-chan string
}

// Lines forwards both RPC and startup diagnostics to the proof's reader.
func (s *appServerHandsProofSession) Lines() <-chan string { return s.lines }

func TestCodexHandsInstalledCLI(t *testing.T) {
	bin := os.Getenv("BREANS_CODEX_HANDS_PROOF_BIN")
	if bin == "" {
		t.Skip("set BREANS_CODEX_HANDS_PROOF_BIN to the installed Codex CLI")
	}
	launcher, err := codexappserver.NewLauncher(codexappserver.Config{
		Sessions: appServerHandsProofRunner{t: t}, Grace: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckAppServerHands(context.Background(), launcher, ports.Binary{Path: bin}, os.Getenv("PATH")); err != nil {
		t.Fatal(err)
	}
}

func TestCodexHandsSettingsGateTerminalInputAndDisableDirectImage(t *testing.T) {
	settings := AppServerHandsSettings("/my home")
	for _, want := range []string{
		`projects={"/my home"={trust_level="untrusted"}}`,
		"features.shell_tool=true",
		"features.write_stdin_approval=true",
		"features.unified_exec_tty=false",
		"features.view_image=false",
		"agents.enabled=false",
		"features.multi_agent=false",
		"features.multi_agent_v2=false",
		"features.multi_agent_v2_dynamic_tools=false",
		"features.shell_snapshot=false",
		"allow_login_shell=false",
		`shell_environment_policy.exclude=["CODEX_HOME","CODEX_API_KEY","OPENAI_API_KEY"]`,
	} {
		if !slices.Contains(settings, want) {
			t.Errorf("hands settings miss %q", want)
		}
	}
}
