package claudecli

import (
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker/clipolicy"
)

func TestRolelessHelperLaunchesWithOnlyExplicitlyGrantedWebSearch(t *testing.T) {
	for _, tt := range []struct {
		name    string
		allowed bool
		native  string
	}{
		{"search allowed", true, "WebSearch"},
		{"search refused", false, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			if tt.allowed {
				ctx = clipolicy.WithWebSearch(ctx)
			}
			runner := &captureRunner{}
			turn := ports.Turn{
				Mode: ports.TurnStart, Ephemeral: true, Tools: producttools.Catalog, Workdir: t.TempDir(), Home: t.TempDir(),
				UserPrompt: "public search only", MCPAddress: "http://127.0.0.1:42/mcp", MCPToken: "fixture",
			}
			_, err := New(Config{Bin: "claude", Runner: runner}).Run(ctx, turn, nil)
			if err != nil || len(runner.processes) != 1 {
				t.Fatalf("helper launches = %d, err = %v", len(runner.processes), err)
			}
			argv := runner.processes[0].Argv
			native := slices.Index(argv, "--tools")
			allowed := slices.Index(argv, "--allowedTools")
			if native < 0 || argv[native+1] != tt.native || allowed < 0 ||
				strings.Contains(argv[allowed+1], "WebSearch") != tt.allowed || !slices.Contains(argv, "--no-session-persistence") {
				t.Fatalf("helper argv = %v", argv)
			}
		})
	}
}

func TestOrdinaryClaudeChatProductReadLaunchesWithWebSearchAndNoNativeTools(t *testing.T) {
	runner := &captureRunner{}
	turn := ports.Turn{
		Mode: ports.TurnStart, Tools: producttools.Catalog, Workdir: t.TempDir(), Home: t.TempDir(),
		UserPrompt: "public search only", MCPAddress: "http://127.0.0.1:42/mcp", MCPToken: "fixture",
	}
	_, err := New(Config{Bin: "claude", Runner: runner}).Run(clipolicy.WithWebSearch(t.Context()), turn, nil)
	if err != nil || len(runner.processes) != 1 {
		t.Fatalf("Chat launches = %d, err = %v", len(runner.processes), err)
	}
	argv := runner.processes[0].Argv
	native, allowed := slices.Index(argv, "--tools"), slices.Index(argv, "--allowedTools")
	if native < 0 || argv[native+1] != "WebSearch" || allowed < 0 || !slices.Contains(strings.Split(argv[allowed+1], ","), "WebSearch") {
		t.Fatalf("Chat argv = %v", argv)
	}
}
