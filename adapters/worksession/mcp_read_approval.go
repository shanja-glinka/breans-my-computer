package worksession

import (
	"encoding/json"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
)

// MCPReadApprovalCommand is the host binary's bounded PermissionRequest hook
// for the fixed Breans read catalog of a Claude READ main session.
const MCPReadApprovalCommand = "breans-mcp-read-approval"

const (
	mcpReadAllowedTools = "mcp__breans__list_resources,mcp__breans__read_message,mcp__breans__read_attachment,mcp__breans__transcribe_audio,mcp__breans__rich_check"
	// mcpReadMaxExternal bounds the external READ tools one hook approves: a worker profile holds at most 256 tools in all.
	mcpReadMaxExternal = 256
	// The hook envelope includes CLI metadata; the MCP request itself keeps
	// its independent 32 KiB transport limit.
	mcpReadHookInputLimit = 64 << 10
	// mcpReadRichCheckHookInputLimit is the bound of the hook input of a call of rich_check alone, which takes a whole message and a window
	// ([producttools.MaxRichCheckArgsBytes]) with the same CLI metadata around it; the transports carry such a call too (F17 of the review of
	// IMPL-078), so the hook that approves it must read it. Every other tool keeps [mcpReadHookInputLimit].
	mcpReadRichCheckHookInputLimit = producttools.MaxRichCheckArgsBytes + 16<<10
)

// mcpReadBreansTools returns the fixed Breans tools that every read session may approve; their input must be a non-empty object.
// rich_check, the check of the look of a message (D-183 item 5), reads nothing of the product and is one of them.
func mcpReadBreansTools() []string {
	return []string{"mcp__breans__list_resources", "mcp__breans__read_message", "mcp__breans__read_attachment", "mcp__breans__transcribe_audio", "mcp__breans__" + producttools.OpRichCheck}
}

// mcpToolName is the Claude name of an MCP tool, mcp__<server>__<tool>, of letters, digits, '_' and '-' only.
var mcpToolName = regexp.MustCompile(`^mcp__[A-Za-z0-9_-]+__[A-Za-z0-9_-]+$`)

// claudeMCPReadHooks returns the hooks object of a read session: the PermissionRequest hook of the fixed read catalogue and of
// the external READ tools of the session (external, mcp__<server>__<tool> names), run by the trusted host binary self
// (IMPL-059 B8d2c). The names are written into the hook command, and that command lives in the settings file the root
// launcher installs, so the agent cannot change them. A worker profile's settings carry the same object (IMPL-059 B8d2b).
func claudeMCPReadHooks(self string, external []string) (map[string]any, error) {
	if !filepath.IsAbs(self) {
		return nil, ErrInvalid
	}
	names, err := mcpReadExternalNames(external)
	if err != nil {
		return nil, err
	}
	// Only the trusted binary path and the checked tool names are shell-quoted. The helper receives no provider
	// environment or request-derived argv.
	words := []string{"exec", "/usr/bin/env", "-i", shellQuote(self), MCPReadApprovalCommand}
	for _, name := range names {
		words = append(words, shellQuote(name))
	}
	command := strings.Join(words, " ")
	fixed := mcpReadBreansTools()
	alternatives := make([]string, 0, len(fixed)+len(names))
	for _, name := range slices.Concat(fixed, names) {
		alternatives = append(alternatives, regexp.QuoteMeta(name))
	}
	return map[string]any{
		"PermissionRequest": []any{map[string]any{
			"matcher": "^(" + strings.Join(alternatives, "|") + ")$",
			"hooks": []any{map[string]any{
				"type":    "command",
				"command": command,
				"timeout": 5,
			}},
		}},
	}, nil
}

// mcpReadExternalNames checks the external READ tool names of one session: at most mcpReadMaxExternal, each a Claude MCP tool
// name and not one of the fixed Breans tools, and no name twice. Any other name refuses the whole hook (ErrInvalid).
func mcpReadExternalNames(names []string) ([]string, error) {
	if len(names) > mcpReadMaxExternal {
		return nil, ErrInvalid
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if len(name) > 256 || !mcpToolName.MatchString(name) || seen[name] || slices.Contains(mcpReadBreansTools(), name) {
			return nil, ErrInvalid
		}
		seen[name] = true
	}
	return names, nil
}

// claudeMCPReadSettings returns the settings of a read session that has no worker profile: the fixed catalogue hook only.
func claudeMCPReadSettings(self string) (string, error) {
	hooks, err := claudeMCPReadHooks(self, nil)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(map[string]any{"hooks": hooks})
	return string(raw), err
}

// RunMCPReadApproval returns the original object input as updatedInput for one
// of the fixed Breans tools (the three reads and rich_check), so Claude 2.1.293 rechecks explicit ask/deny,
// interaction and managed MCP ceilings before allowing the plan-mode fallback.
// external are the external READ tools of this session, named by the hook command
// that the root launcher installed (IMPL-059 B8d2c): each of them is approved with
// any object input, {} included. It reads no files or environment, emits no
// permission updates, and returns 2 without a decision for invalid, empty (for the
// fixed tools), oversized or unrelated hook requests.
func RunMCPReadApproval(in io.Reader, out io.Writer, external []string) int {
	names, err := mcpReadExternalNames(external)
	if err != nil {
		return 2
	}
	raw, err := io.ReadAll(io.LimitReader(in, mcpReadRichCheckHookInputLimit+1))
	if err != nil || len(raw) == 0 || len(raw) > mcpReadRichCheckHookInputLimit || !utf8.Valid(raw) {
		return 2
	}
	var request map[string]json.RawMessage
	if err := json.Unmarshal(raw, &request); err != nil {
		return 2
	}
	var event, tool string
	if json.Unmarshal(request["hook_event_name"], &event) != nil || event != "PermissionRequest" ||
		json.Unmarshal(request["tool_name"], &tool) != nil {
		return 2
	}
	if len(raw) > mcpReadHookInputLimit && tool != "mcp__breans__"+producttools.OpRichCheck {
		// Only a call of rich_check may be larger than the ordinary bound of the input.
		return 2
	}
	input := request["tool_input"]
	var object map[string]json.RawMessage
	if json.Unmarshal(input, &object) != nil || object == nil {
		return 2
	}
	switch {
	case slices.Contains(mcpReadBreansTools(), tool):
		if len(object) == 0 {
			return 2
		}
	case slices.Contains(names, tool):
		// An external READ tool of this session: its arguments are the tool's own, so {} is approved too.
	default:
		return 2
	}
	// Keep the original JSON object bytes, including numeric values, rather
	// than rebuilding arguments or forwarding upstream hook output fields.
	response := append([]byte(`{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"allow","updatedInput":`), input...)
	response = append(response, []byte("}}}\n")...)
	n, err := out.Write(response)
	if err != nil || n != len(response) {
		return 2
	}
	return 0
}
