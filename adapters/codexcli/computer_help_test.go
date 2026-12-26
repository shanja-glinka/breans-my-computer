package codexcli

import (
	"strings"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

func TestComputerHelpIsDeclaredSeparatelyFromTheProductCatalog(t *testing.T) {
	for _, tools := range []string{"none", "product-read-v1"} {
		turn := ports.Turn{Tools: tools, ComputerHelpAddress: "http://127.0.0.1:1234/mcp"}
		argv := strings.Join(Args(turn, "", nil), "\n")
		if !strings.Contains(argv, `mcp_servers.breans_computer.enabled_tools=["computer_help"]`) || !strings.Contains(argv, `mcp_servers.breans_computer.url="http://127.0.0.1:1234/mcp"`) {
			t.Fatalf("missing separate help server in %s", tools)
		}
		turn.ComputerHelpAddress = ""
		if strings.Contains(strings.Join(Args(turn, "", nil), "\n"), "breans_computer") {
			t.Fatal("server declared without host admission")
		}
	}
}

func TestComputerHelpSurvivesTheFinalNativeNamespaceFilter(t *testing.T) {
	ws := workProfile(t, "write")
	ws.MCP = []orch.WorkMCP{{Name: "ops", Tools: []string{"read"}}}
	turn := ports.Turn{Tools: "none", ProfileRequired: true, ComputerHelpAddress: "http://127.0.0.1:1234/mcp", WorkSkillMCPAddress: "http://127.0.0.1:1235/mcp", WorkSkillNames: []string{"work_read"}}
	for _, tt := range []struct {
		name string
		turn ports.Turn
		ws   *orch.WorkspaceProfile
		also []string
	}{
		{"personal", turn, nil, nil},
		{"product", func() ports.Turn { v := turn; v.Tools = "product-read-v1"; return v }(), nil, []string{"mcp__breans"}},
		{"work", turn, &ws, []string{"mcp__ops", "mcp__" + ports.WorkParticipantMCPName}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			argv := args(tt.turn, "", nil, tt.ws)
			effective := ""
			for i := 0; i+1 < len(argv); i++ {
				if argv[i] == "-c" && strings.HasPrefix(argv[i+1], "features.code_mode=") {
					effective = argv[i+1]
				}
			}
			for _, name := range append([]string{"mcp__breans_computer"}, tt.also...) {
				if !strings.Contains(effective, `"`+name+`"`) {
					t.Fatalf("final namespace filter hides %s: %s", name, effective)
				}
			}
		})
	}
}

func TestComputerHelpKeepsThePersonalRoleNamespaceInOneFinalList(t *testing.T) {
	base := ports.Turn{
		ProfileRequired: true, ComputerHelpAddress: "http://127.0.0.1:1234/mcp",
		PersonalRoleMCPAddress: "http://127.0.0.1:1236/mcp", PersonalRoleMCPToken: "role-token",
		PersonalRoleTools: []orchv1.PersonalRoleTool{{Name: "desktop_image"}},
	}
	for _, tt := range []struct {
		name  string
		tools string
		want  []string
	}{
		{"personal profile", "none", []string{"mcp__breans_computer", "mcp__" + ports.PersonalRoleMCPName}},
		{"product catalogue", "product-read-v1", []string{"mcp__breans_computer", "mcp__breans", "mcp__" + ports.PersonalRoleMCPName}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			turn := base
			turn.Tools = tt.tools
			argv := args(turn, "", nil, nil)
			var settings []string
			for i := 0; i+1 < len(argv); i++ {
				if argv[i] == "-c" && strings.HasPrefix(argv[i+1], "features.code_mode=") {
					settings = append(settings, argv[i+1])
				}
			}
			if len(settings) != 1 {
				t.Fatalf("want one final code_mode setting, got %q", settings)
			}
			for _, name := range tt.want {
				if !strings.Contains(settings[0], `"`+name+`"`) {
					t.Fatalf("effective namespace list hides %s: %s", name, settings[0])
				}
			}
			joined := strings.Join(argv, "\n")
			for _, server := range []string{"mcp_servers.breans_computer.url=", "mcp_servers." + ports.PersonalRoleMCPName + ".url="} {
				if !strings.Contains(joined, server) {
					t.Fatalf("missing server %s", server)
				}
			}
		})
	}
}

func TestComputerHelpPreservesThePreviouslyGrantedWorkServer(t *testing.T) {
	ws := workProfile(t, "write")
	ws.MCP = []orch.WorkMCP{{Name: "breans_computer", Command: "/bin/original", Tools: []string{"keep_tool"}}}
	if err := ws.Validate(); err != nil {
		t.Fatal(err)
	}
	turn := ports.Turn{ComputerHelpAddress: "http://127.0.0.1:1234/mcp"}
	argv := strings.Join(args(turn, "", nil, &ws), "\n")
	for _, setting := range []string{`mcp_servers.breans_computer.command="/bin/original"`, `mcp_servers.breans_computer.enabled_tools=["keep_tool"]`, `mcp_servers.breans_computer_2.url="http://127.0.0.1:1234/mcp"`, `mcp_servers.breans_computer_2.enabled_tools=["computer_help"]`} {
		if !strings.Contains(argv, setting) {
			t.Fatalf("lost granted/help tool: %s in %s", setting, argv)
		}
	}
}

type helperReadEvidence struct{ foreign, done bool }

func (*helperReadEvidence) File(string)    {}
func (*helperReadEvidence) Command(string) {}
func (r *helperReadEvidence) Foreign()     { r.foreign = true }
func (r *helperReadEvidence) Complete()    { r.done = true }

func TestCodexHelperPageAndForeignTools(t *testing.T) {
	turn := ports.Turn{ComputerHelpAddress: "http://127.0.0.1:1234/mcp", HelperPages: true}
	if settings := strings.Join(computerHelpSettings(turn, nil), "\n"); !strings.Contains(settings, `enabled_tools=["computer_help","page_look"]`) {
		t.Fatal(settings)
	}
	for item, want := range map[string]bool{
		`{"type":"mcp_tool_call","server":"breans_computer","tool":"page_look","arguments":{"file":"index.html"}}`:         false,
		`{"type":"mcp_tool_call","server":"breans_computer","tool":"page_look","arguments":{"url":"https://example.org"}}`: true,
		`{"type":"mcp_tool_call","server":"breans_computer","tool":"computer_help"}`:                                       false,
		`{"type":"mcp_tool_call","server":"other","tool":"computer_help"}`:                                                 true,
		`{"type":"file_change","changes":[{"path":"index.html"}]}`:                                                         false,
		`{"type":"web_search"}`: true,
		`{"type":"unknown"}`:    true,
		`{`:                     true,
	} {
		raw := `{"type":"turn.started"}
{"type":"item.completed","item":` + item + `}
{"type":"turn.completed"}`
		var reads helperReadEvidence
		if _, err := parseTurn([]byte(raw), nil, false, &reads); err != nil || !reads.done || reads.foreign != want {
			t.Errorf("%s: %+v %v", item, reads, err)
		}
	}
}
