package codexcli

import (
	"slices"
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func effectiveCodeMode(argv []string) string {
	last := ""
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "-c" && strings.HasPrefix(argv[i+1], "features.code_mode=") {
			last = argv[i+1]
		}
	}
	return last
}

// TestRichCheckTurnDeclaresOnlyTheCheck pins the Codex configuration of a turn of the rich-check policy (D-183 item 5): one server,
// one enabled tool, the bearer by variable and not on the command line, and the check alone in the model-visible namespace list
// (the last list stays), with or without the deny profile and the computer-help server.
func TestRichCheckTurnDeclaresOnlyTheCheck(t *testing.T) {
	t.Parallel()
	base := ports.Turn{Tools: "none", RichCheckAddress: "http://127.0.0.1:4321/mcp", RichCheckToken: "rich-token"}
	for name, mutate := range map[string]func(*ports.Turn){
		"read-only sandbox": func(*ports.Turn) {},
		"deny profile":      func(t *ports.Turn) { t.ProfileRequired = true },
		"with computer help": func(t *ports.Turn) {
			t.ProfileRequired = true
			t.ComputerHelpAddress = "http://127.0.0.1:4322/mcp"
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			turn := base
			mutate(&turn)
			argv := Args(turn, "", nil)
			joined := strings.Join(argv, "\n")
			for _, want := range []string{
				`mcp_servers.breans.url="http://127.0.0.1:4321/mcp"`,
				`mcp_servers.breans.bearer_token_env_var="BREANS_RICH_CHECK_TOKEN"`,
				`mcp_servers.breans.enabled_tools=["rich_check"]`,
				`mcp_servers.breans.required=true`,
			} {
				if !strings.Contains(joined, want) {
					t.Fatalf("missing %s in %s", want, joined)
				}
			}
			if strings.Contains(joined, "rich-token") {
				t.Fatal("the bearer is on the command line")
			}
			mode := effectiveCodeMode(argv)
			if !strings.Contains(mode, `"mcp__breans"`) {
				t.Fatalf("the check is hidden by the final namespace list: %s", mode)
			}
			if strings.Contains(joined, "list_resources") || strings.Contains(joined, "read_message") {
				t.Fatalf("a product read is enabled: %s", joined)
			}
			if turn.ComputerHelpAddress != "" && !strings.Contains(mode, `"mcp__breans_computer"`) {
				t.Fatalf("the help server is hidden: %s", mode)
			}
			if turn.ComputerHelpAddress == "" && strings.Count(joined, "features.code_mode=") != 1 && turn.ProfileRequired {
				t.Fatalf("the namespace list is not single: %s", joined)
			}
		})
	}
}

// TestRichCheckTokenReachesTheCLIByEnvironment pins the other half: the variable the config names carries the bearer.
func TestRichCheckTokenReachesTheCLIByEnvironment(t *testing.T) {
	t.Parallel()
	e := &Executor{}
	env := e.env(ports.Turn{RichCheckToken: "rich-token", Home: t.TempDir()})
	if !slices.Contains(env, "BREANS_RICH_CHECK_TOKEN=rich-token") {
		t.Fatalf("the bearer is not in the environment: %v", env)
	}
	if env := e.env(ports.Turn{Home: t.TempDir()}); slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "BREANS_RICH_CHECK_TOKEN") }) {
		t.Fatal("a turn without the check carries its variable")
	}
}

// TestATurnWithoutTheCheckIsDeclaredAsBefore pins that no other turn changes: no address, no server.
func TestATurnWithoutTheCheckIsDeclaredAsBefore(t *testing.T) {
	t.Parallel()
	if got := richCheckSettings(ports.Turn{Tools: "none"}); got != nil {
		t.Fatalf("settings without an address: %v", got)
	}
	if strings.Contains(strings.Join(Args(ports.Turn{Tools: "none", ProfileRequired: true}, "", nil), "\n"), "mcp_servers.breans.") {
		t.Fatal("a turn without the check declares its server")
	}
}
