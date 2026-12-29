package codexcli

import (
	"fmt"
	"slices"
	"strings"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func productSettings(t ports.Turn) []string {
	namespaces := []string{"mcp__breans"}
	if t.PersonalRoleMCPAddress != "" {
		namespaces = append(namespaces, "mcp__"+ports.PersonalRoleMCPName)
	}
	settings := []string{
		fmt.Sprintf("mcp_servers.breans.url=%q", t.MCPAddress),
		`mcp_servers.breans.bearer_token_env_var="BREANS_TOOL_TOKEN"`,
		`mcp_servers.breans.required=true`,
		`mcp_servers.breans.enabled_tools=["list_resources","read_message","read_attachment","transcribe_audio","rich_check"]`,
		`mcp_servers.breans.default_tools_approval_mode="auto"`,
		`mcp_servers.breans.tool_timeout_sec=30`,
		`features.shell_snapshot=false`,
		`features.js_repl=false`,
		`features.goals=false`,
		`features.image_generation=false`,
		// Removed compatibility flag in Codex 0.161.0 (checked there; not re-checked
		// on 0.168.0 or 0.169.0); it does not remove
		// the catalog-selected native ApplyPatch handler or grant writes.
		`features.apply_patch_freeform=false`,
		// Explicit model metadata can select CodeModeOnly despite enabled=false.
		// Keep only the registered product namespace directly model-visible.
		"features.code_mode={enabled=false,direct_only_tool_namespaces=" + tomlList(namespaces) + "}",
		`shell_environment_policy.inherit="none"`,
		`shell_environment_policy.set={PATH="/usr/local/bin:/usr/bin:/bin",LANG="C.UTF-8"}`,
	}
	settings = append(settings, `default_permissions="breans"`, "permissions.breans.filesystem="+productFilesystem(t), `permissions.breans.network.enabled=false`)
	if !t.NativeTools {
		// Codex 0.161.0 gates its local image handler through features.view_image
		// (checked there; not re-checked on 0.168.0 or 0.169.0).
		settings = append(settings, `features.shell_tool=false`, `features.unified_exec=false`, `features.view_image=false`)
	}
	return settings
}

// webSearchSetting is the hosted web search of a product-catalogue turn: live under the host's permission, otherwise off.
// The hosted tool does not go through the sandbox network, so without this setting a Codex turn would keep the CLI's default
// search whatever the dispatch policy says (IMPL-083 phase 3 final review F11; values checked on Codex 0.174.0).
func webSearchSetting(allowed bool) string {
	if allowed {
		return `web_search="live"`
	}
	return `web_search="disabled"`
}

// profileSettings is the personal deny profile of a non-catalogue turn (D-92 item 8). The turn has no
// shell, no unified exec, no local image, no MCP and no product catalogue. Its filesystem permission
// profile denies the root and the CLI's own folders, and the network is off. It replaces the
// read-only sandbox of the turn, which otherwise still reads every file of the host user.
func profileSettings(t ports.Turn) []string {
	directNamespaces := []string{}
	if t.PersonalRoleMCPAddress != "" {
		directNamespaces = append(directNamespaces, "mcp__"+ports.PersonalRoleMCPName)
	}
	return []string{
		`features.shell_tool=false`,
		`features.unified_exec=false`,
		`features.view_image=false`,
		`features.shell_snapshot=false`,
		`features.js_repl=false`,
		`features.goals=false`,
		`features.image_generation=false`,
		`features.apply_patch_freeform=false`,
		"features.code_mode={enabled=false,direct_only_tool_namespaces=" + tomlList(directNamespaces) + "}",
		`shell_environment_policy.inherit="none"`,
		`shell_environment_policy.set={PATH="/usr/local/bin:/usr/bin:/bin",LANG="C.UTF-8"}`,
		`default_permissions="personal"`,
		"permissions.personal.filesystem=" + productFilesystem(t),
		`permissions.personal.network.enabled=false`,
	}
}

func productFilesystem(t ports.Turn) string {
	policy := map[string]string{
		":root":            `"deny"`,
		":minimal":         `"read"`,
		":workspace_roots": `{"."="read"}`,
		"/proc":            `"deny"`,
	}
	for _, path := range append([]string{t.CredentialHome, t.Home, t.CLIHome, t.Journal}, t.ToolDenyPaths...) {
		if path != "" {
			policy[path] = `"deny"`
		}
	}
	paths := make([]string, 0, len(policy))
	for path := range policy {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	entries := make([]string, len(paths))
	for i, path := range paths {
		entries[i] = productFilesystemKey(path) + "=" + policy[path]
	}
	// The pinned override parser splits the LHS on every dot without decoding
	// quoted keys. Keep paths inside one TOML value, with exact-key last wins.
	return "{" + strings.Join(entries, ",") + "}"
}

func productFilesystemKey(path string) string {
	var key strings.Builder
	key.WriteByte('"')
	for i := range len(path) {
		char := path[i]
		switch char {
		case '"', '\\':
			key.WriteByte('\\')
			key.WriteByte(char)
		default:
			if char < 0x20 || char == 0x7f {
				// TOML basic strings accept Unicode escapes, not Go's \\xNN.
				fmt.Fprintf(&key, `\u%04X`, char)
			} else {
				key.WriteByte(char)
			}
		}
	}
	key.WriteByte('"')
	return key.String()
}
