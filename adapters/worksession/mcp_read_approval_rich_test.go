package worksession

import (
	"bytes"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
)

// F17 of the review of IMPL-078: the READ hook of a Claude session approves a call of rich_check as large as the transports carry it (a whole
// message and a window), and no other tool above the ordinary 64 KiB of its input.
func TestRunMCPReadApprovalTakesALargeCallOfRichCheckAndNoOtherLargeCall(t *testing.T) {
	call := func(tool, markdown string) int {
		request := []byte(`{"hook_event_name":"PermissionRequest","session_id":"s","cwd":"/work","tool_name":"` + tool + `","tool_input":{"markdown":"` + markdown + `"}}`)
		var out bytes.Buffer
		return RunMCPReadApproval(bytes.NewReader(request), &out, nil)
	}
	big := strings.Repeat("x", mcpReadHookInputLimit+8<<10) // 72 KiB: over the ordinary bound
	if code := call("mcp__breans__"+producttools.OpRichCheck, big); code != 0 {
		t.Fatalf("a call of rich_check of %d bytes: exit %d", len(big), code)
	}
	if code := call("mcp__breans__read_message", big); code != 2 {
		t.Fatalf("a large read: exit %d, want 2", code)
	}
	if code := call("mcp__breans__"+producttools.OpRichCheck, strings.Repeat("x", mcpReadRichCheckHookInputLimit)); code != 2 {
		t.Fatalf("a call over the bound of the check: exit %d, want 2", code)
	}
	if code := call("mcp__breans__"+producttools.OpRichCheck, strings.Repeat("x", mcpReadHookInputLimit-1<<10)); code != 0 {
		t.Fatalf("a call of rich_check under the ordinary bound: exit %d", code)
	}
}
