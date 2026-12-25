package orchestration

import "github.com/shanja-glinka/agent-threads/services/main/internal/wire/mcpcatalog"

// The closed catalogue of the MCP tools a Work role may be granted lives in the wire package mcpcatalog, which Core
// reads too: Core's domain may not import this package (depguard core-no-new-services), so the one list sits in a
// standard-library-only contract package that both sides may import. The host reads it through these names.

// MCPServerDevOps is the name of the DevOps MCP server in capability names ("mcp:devops:<tool>").
const MCPServerDevOps = mcpcatalog.MCPServerDevOps

// MCPCatalogTools returns the tool names of the closed catalogue for the server, sorted; an unknown server has none.
func MCPCatalogTools(server string) []string { return mcpcatalog.MCPCatalogTools(server) }

// ActionTool reports whether the tool name marks an action (a change), which no role may be granted.
func ActionTool(tool string) bool { return mcpcatalog.ActionTool(tool) }

// MCPAllowed reports whether the tool of the server is in the closed catalogue and is not an action.
func MCPAllowed(server, tool string) bool { return mcpcatalog.MCPAllowed(server, tool) }

// MCPCapability is the capability name of one MCP tool: "mcp:<server>:<tool>".
func MCPCapability(server, tool string) string { return mcpcatalog.MCPCapability(server, tool) }
