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

type workSkillCapture struct {
	t                        *testing.T
	process                  ports.Process
	configPath, settingsPath string
}

func (*workSkillCapture) Resolve(string) (ports.Binary, error) {
	return ports.Binary{Path: "/cli/claude"}, nil
}

func (r *workSkillCapture) Run(_ context.Context, p ports.Process) ([]byte, error) {
	r.t.Helper()
	r.process = p
	for i, arg := range p.Argv {
		if arg == "--mcp-config" {
			r.configPath = p.Argv[i+1]
		}
		if arg == "--settings" {
			r.settingsPath = p.Argv[i+1]
		}
	}
	for _, path := range []string{r.configPath, r.settingsPath} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			r.t.Fatalf("private config mode: %v, %v", info, err)
		}
	}
	raw, err := os.ReadFile(r.configPath)
	if err != nil {
		r.t.Fatal(err)
	}
	var cfg struct {
		Servers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		r.t.Fatal(err)
	}
	internal, external := cfg.Servers[ports.WorkParticipantMCPName], cfg.Servers["devops"]
	if len(cfg.Servers) != 2 || internal["type"] != "http" || internal["alwaysLoad"] != true || internal["headers"].(map[string]any)["Authorization"] != "Bearer internal-secret" || external["type"] != "stdio" || external["env"].(map[string]any)["DEVOPS_TOKEN"] != "external-secret" {
		r.t.Fatal("HTTP and stdio servers did not compose")
	}
	raw, err = os.ReadFile(r.settingsPath)
	if err != nil {
		r.t.Fatal(err)
	}
	var settings struct {
		Permissions struct {
			Allow []string `json:"allow"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		r.t.Fatal(err)
	}
	for _, tool := range coreports.WorkParticipantSkillsV1() {
		if !slices.Contains(settings.Permissions.Allow, mcpToolRule(ports.WorkParticipantMCPName, tool)) {
			r.t.Errorf("missing permission for %s", tool)
		}
	}
	if !slices.Contains(settings.Permissions.Allow, "mcp__devops__watch_status") {
		r.t.Fatal("external tool permission lost")
	}
	for _, arg := range slices.Concat(p.Argv, p.Env) {
		if strings.Contains(arg, "internal-secret") || strings.Contains(arg, "external-secret") {
			r.t.Fatal("secret reached argv or inherited CLI environment")
		}
	}
	return []byte(`{"type":"result","subtype":"success","is_error":false,"result":"ok","session_id":"s"}`), nil
}

func TestNativeWorkSkillsComposeInPrivateClaudeConfig(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"none", "read"} {
		t.Run(mode, func(t *testing.T) {
			ws := workProfile(t, "read")
			if mode == "none" {
				ws = orch.WorkspaceProfile{Mode: mode}
			}
			ws.MCP = []orch.WorkMCP{{Name: "devops", Command: "/devops", Env: []string{"DEVOPS_TOKEN=external-secret"}, Tools: []string{"watch.status"}}}
			turn := ports.Turn{Home: t.TempDir(), Workdir: t.TempDir(), WorkSkillMCPAddress: "http://127.0.0.1:1234/mcp", WorkSkillMCPToken: "internal-secret", WorkSkillNames: coreports.WorkParticipantSkillsV1()}
			runner := &workSkillCapture{t: t}
			if _, err := New(Config{Runner: runner, OwnLogin: true, Bare: true}).RunWorkspace(t.Context(), turn, ws, nil); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{runner.configPath, runner.settingsPath} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("private config survives completion: %v", err)
				}
			}
			i := slices.Index(runner.process.Argv, "--tools")
			if mode == "none" && (i < 0 || runner.process.Argv[i+1] != "WebSearch") {
				t.Fatal("folderless Work should allow public search only among builtins")
			}
		})
	}
}

func TestClaudeNativeWorkTransportRefusesIncompleteOrUnscopedCatalog(t *testing.T) {
	t.Parallel()
	runner := &captureRunner{}
	e := New(Config{Runner: runner, OwnLogin: true})
	turn := ports.Turn{WorkSkillMCPAddress: "http://127.0.0.1:1234/mcp", WorkSkillNames: coreports.WorkParticipantSkillsV1()}
	if _, err := e.RunWorkspace(t.Context(), turn, orch.WorkspaceProfile{Mode: "none", NativeWorkSkills: true}, nil); err == nil || len(runner.processes) != 0 {
		t.Fatal("incomplete native transport started")
	}
	turn.WorkSkillMCPToken = "private-token"
	if _, err := e.Run(t.Context(), turn, nil); err == nil || len(runner.processes) != 0 {
		t.Fatal("native transport fell through ordinary Run")
	}
}
