package claudecli

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	coreports "github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// TestWorkParticipantTurnAllowsTheCheckBesideTheFrozenCatalog pins D-183 item 5 for a Claude Work turn: the catalog the admission
// froze is allowed as before, and rich_check of the same server is allowed beside it.
func TestWorkParticipantTurnAllowsTheCheckBesideTheFrozenCatalog(t *testing.T) {
	t.Parallel()
	turn := ports.Turn{WorkSkillMCPAddress: "http://127.0.0.1:1234/mcp", WorkSkillMCPToken: "token", WorkSkillNames: coreports.WorkParticipantSkillsV1()}
	settings, _, cleanup, err := workSkillFiles(t.TempDir(), orch.WorkspaceProfile{Mode: "none"}, nil, "", turn)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	raw, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Permissions struct {
			Allow []string `json:"allow"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, name := range append(slices.Clone(turn.WorkSkillNames), "rich_check") {
		if rule := mcpToolRule(ports.WorkParticipantMCPName, name); !slices.Contains(decoded.Permissions.Allow, rule) {
			t.Fatalf("%s is not allowed: %v", rule, decoded.Permissions.Allow)
		}
	}
}

// configRunner reads the --mcp-config file the argv names while the process would run: the host removes it when the turn ends.
type configRunner struct {
	captureRunner
	config string
}

func (r *configRunner) Run(ctx context.Context, p ports.Process) ([]byte, error) {
	if i := slices.Index(p.Argv, "--mcp-config"); i >= 0 && i+1 < len(p.Argv) {
		raw, err := os.ReadFile(p.Argv[i+1])
		if err != nil {
			return nil, err
		}
		r.config = string(raw)
	}
	return r.captureRunner.Run(ctx, p)
}

// TestRichCheckTurnAllowsOnlyTheCheck pins the Claude configuration of a turn of the rich-check policy (D-183 item 5): no built-in
// tool, one --mcp-config that declares the check server, and exactly mcp__breans__rich_check allowed, with no wildcard. With the
// computer-help server beside it both are in the one file and the one allow list.
func TestRichCheckTurnAllowsOnlyTheCheck(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		help    bool
		allowed string
		servers []string
	}{
		"check only":         {false, "mcp__breans__rich_check", []string{"breans"}},
		"with computer help": {true, "mcp__breans_computer__computer_help,mcp__breans__rich_check", []string{"breans", "breans_computer"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner := &configRunner{}
			turn := ports.Turn{UserPrompt: "hi", Home: t.TempDir(), Workdir: t.TempDir(), RichCheckAddress: "http://127.0.0.1:4321/mcp", RichCheckToken: "rich-token"}
			if tc.help {
				turn.ComputerHelpAddress, turn.ComputerHelpToken = "http://127.0.0.1:4322/mcp", "help-token"
			}
			if _, err := New(Config{Bin: "claude", Runner: runner, managed: managedFixture(t)}).Run(context.Background(), turn, nil); err != nil {
				t.Fatal(err)
			}
			argv := runner.processes[0].Argv
			if i := slices.Index(argv, "--tools"); i < 0 || argv[i+1] != "" {
				t.Fatalf("a built-in tool is offered: %v", argv)
			}
			if i := slices.Index(argv, "--allowedTools"); i < 0 || argv[i+1] != tc.allowed || slices.Index(argv[i+1:], "--allowedTools") >= 0 {
				t.Fatalf("allowed tools %v, want one list %q", argv, tc.allowed)
			}
			if strings.Count(strings.Join(argv, " "), "--mcp-config") != 1 || !slices.Contains(argv, "--strict-mcp-config") {
				t.Fatalf("the CLI is not given one strict MCP config: %v", argv)
			}
			var cfg struct {
				Servers map[string]struct {
					URL     string            `json:"url"`
					Headers map[string]string `json:"headers"`
				} `json:"mcpServers"`
			}
			if err := json.Unmarshal([]byte(runner.config), &cfg); err != nil {
				t.Fatal(err)
			}
			got := make([]string, 0, len(cfg.Servers))
			for name := range cfg.Servers {
				got = append(got, name)
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.servers) || cfg.Servers["breans"].URL != turn.RichCheckAddress || cfg.Servers["breans"].Headers["Authorization"] != "Bearer rich-token" {
				t.Fatalf("servers %v, config %s", got, runner.config)
			}
		})
	}
}

// TestATurnWithoutTheCheckServerGetsNoMCPConfig pins that nothing changes for the other turns: no address, no config.
func TestATurnWithoutTheCheckServerGetsNoMCPConfig(t *testing.T) {
	t.Parallel()
	runner := &configRunner{}
	turn := ports.Turn{UserPrompt: "hi", Home: t.TempDir(), Workdir: t.TempDir()}
	if _, err := New(Config{Bin: "claude", Runner: runner, managed: managedFixture(t)}).Run(context.Background(), turn, nil); err != nil {
		t.Fatal(err)
	}
	if argv := runner.processes[0].Argv; slices.Contains(argv, "--mcp-config") || slices.Contains(argv, "--allowedTools") {
		t.Fatalf("a plain turn got an MCP config: %v", argv)
	}
}
