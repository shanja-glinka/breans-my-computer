package codexcli

import (
	"slices"
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	coreports "github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestNativeWorkSkillsComposeWithExternalMCPInBothProfiles(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"none", "read"} {
		t.Run(mode, func(t *testing.T) {
			ws := workProfile(t, "read")
			if mode == "none" {
				ws = orch.WorkspaceProfile{Mode: mode}
			}
			ws.MCP = []orch.WorkMCP{{Name: "devops", Command: "/devops", Env: []string{"DEVOPS_TOKEN=external-secret"}, Tools: []string{"watch.status"}}}
			turn := ports.Turn{
				Home: t.TempDir(), Workdir: t.TempDir(), ProfileRequired: true,
				SystemPrompt: "app-owned Work skills v1", WorkSkillMCPAddress: "http://127.0.0.1:1234/mcp",
				WorkSkillMCPToken: "internal-secret", WorkSkillNames: coreports.WorkParticipantSkillsV1(),
			}
			runner := &captureRunner{}
			e := New(Config{Runner: runner, OwnLogin: true, Env: ownHome(t)})
			if _, err := e.RunWorkspace(t.Context(), turn, ws, nil); err != nil {
				t.Fatal(err)
			}
			p := runner.processes[0]
			argv := strings.Join(p.Argv, "\n")
			for _, want := range []string{`mcp_servers.breans_work.required=true`, `mcp_servers.breans_work.url="http://127.0.0.1:1234/mcp"`, `mcp_servers.breans_work.enabled_tools=` + tomlList(append(slices.Clone(turn.WorkSkillNames), "rich_check")), `mcp_servers.devops.command="/devops"`, `mcp_servers.devops.enabled_tools=["watch.status"]`, `shell_environment_policy.inherit="none"`, `direct_only_tool_namespaces=["mcp__breans_work","mcp__devops"]`} {
				if !strings.Contains(argv, want) {
					t.Errorf("missing %s", want)
				}
			}
			if strings.Contains(argv, "internal-secret") || strings.Contains(argv, "external-secret") {
				t.Fatal("secret reached argv")
			}
			if !slices.Contains(p.Env, workSkillTokenEnv+"=internal-secret") || !slices.Contains(p.Env, "DEVOPS_TOKEN=external-secret") {
				t.Fatal("CLI did not receive server credentials")
			}
			if mode == "none" && !strings.Contains(argv, "features.shell_tool=false") {
				t.Fatal("folderless turn enabled shell")
			}
			if len(runner.agents) != 1 || runner.agents[0] != turn.SystemPrompt {
				t.Fatal("pinned skills absent from explicit instruction channel")
			}
		})
	}
}

func TestNativeWorkTransportNeverSilentlyFallsBack(t *testing.T) {
	t.Parallel()
	runner := &captureRunner{}
	e := New(Config{Runner: runner, OwnLogin: true})
	turn := ports.Turn{WorkSkillMCPAddress: "http://127.0.0.1:1234/mcp", WorkSkillNames: coreports.WorkParticipantSkillsV1()}
	if _, err := e.RunWorkspace(t.Context(), turn, orch.WorkspaceProfile{Mode: "none"}, nil); err == nil || len(runner.processes) != 0 {
		t.Fatal("incomplete native transport started")
	}
	turn.WorkSkillMCPToken = "secret"
	if _, err := e.Run(t.Context(), turn, nil); err == nil || len(runner.processes) != 0 {
		t.Fatal("native transport fell through ordinary Run")
	}
}
