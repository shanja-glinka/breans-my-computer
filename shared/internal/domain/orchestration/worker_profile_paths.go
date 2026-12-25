package orchestration

import "strings"

// WorkerMCPPathPrefix is the path prefix of the external MCP servers of a worker profile on the local listener of a
// work session. The product server keeps the path /mcp of the same listener and token; a server name follows the
// prefix, so http://127.0.0.1:port/mcp/workers/{name} addresses the server {name}.
const WorkerMCPPathPrefix = "/mcp/workers/"

// WorkerMCPPath returns the path of the external server name on the session listener: WorkerMCPPathPrefix followed by
// name. It does not check name; [ValidWorkerServerName] does, and a path whose name is not valid is never routed.
func WorkerMCPPath(name string) string {
	return WorkerMCPPathPrefix + name
}

// WorkerServerNameFromPath returns the server name that path addresses under [WorkerMCPPathPrefix] and true. It returns
// false for any other path, and for a remainder that is not a valid server name, so a path is never routed to a name
// the profile could not have declared.
func WorkerServerNameFromPath(path string) (string, bool) {
	name, found := strings.CutPrefix(path, WorkerMCPPathPrefix)
	if !found || !ValidWorkerServerName(name) {
		return "", false
	}
	return name, true
}

// ValidWorkerServerName reports whether name is a legal name of an external MCP server: 1 to 32 characters of a-z, 0-9,
// _ and -, starting with a letter, and without a double underscore, which the CLI naming of tools uses as a separator.
// The profile domain applies the same rule, so a name saved there is routable here.
func ValidWorkerServerName(name string) bool {
	return validServerName(name) && !strings.Contains(name, "__")
}

// ValidWorkerToolName reports whether name is a legal tool name of an external MCP server: 1 to 64 characters of A-Z,
// a-z, 0-9, _ and -. A dot is refused, as the profile domain refuses it.
func ValidWorkerToolName(name string) bool {
	return validToolName(name)
}
