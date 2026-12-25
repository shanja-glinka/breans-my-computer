package codexcli_test

import (
	"strings"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
)

// lastSetting is the value of the last `-c key=...` override of argv: the one Codex applies.
func lastSetting(args []string, key string) string {
	last := ""
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-c" && strings.HasPrefix(args[i+1], key+"=") {
			last = args[i+1]
		}
	}
	return last
}

// D-87: the history file of the shared login folder never receives a prompt. Every automatic turn
// (start, resume, product tools, plain) pins history.persistence="none" after the worker's own
// overrides, so an override cannot turn it back on.
func TestEveryCodexTurnPinsHistoryOffAfterWorkerOverrides(t *testing.T) {
	t.Parallel()
	turns := map[string]ports.Turn{
		"start":   {Workdir: "/work"},
		"resume":  {Mode: ports.TurnResume, NativeHandle: "t-1"},
		"product": {Workdir: "/work", Tools: "product-read-v1", MCPAddress: "http://127.0.0.1:1/mcp"},
	}
	for name, turn := range turns {
		args := codexcli.Args(turn, "", []string{`history.persistence="save-all"`})
		if got := lastSetting(args, "history.persistence"); got != `history.persistence="none"` {
			t.Errorf("%s: the effective history setting is %q in %v", name, got, args)
		}
	}
}
