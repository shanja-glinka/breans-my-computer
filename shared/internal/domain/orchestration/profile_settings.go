package orchestration

import "path/filepath"

// ProfileSettingsDir is the folder of a session root that holds the Claude settings of a worker
// profile (IMPL-059 B8d2a). The root launcher makes it root:agent 0750; the agent group reads it
// and cannot write it. The launcher's profile-settings verb (provision.sh) uses the same name.
const ProfileSettingsDir = "profile"

// ProfileSettingsFile is the settings file inside [ProfileSettingsDir] (root:agent 0640, one link).
const ProfileSettingsFile = "settings.json"

// ProfileSettingsPath returns the path of the settings file of a session root. The unit sees the
// session root at its own path, so this is the path the Claude CLI reads inside the unit as well.
func ProfileSettingsPath(sessionRoot string) string {
	return filepath.Join(sessionRoot, ProfileSettingsDir, ProfileSettingsFile)
}

// ProfileMCPFile is the MCP configuration of a worker profile's HTTP servers, the CLI's --mcp-config file, inside
// [ProfileSettingsDir] beside the settings (root:agent 0640, one link). The root launcher writes it from the same
// profile-settings call as the settings (IMPL-059 B8d2c); the host never writes it into the agent-writable session home.
const ProfileMCPFile = "mcp.json"

// ProfileMCPPath returns the path of the MCP configuration of a session root, as the unit sees it (see [ProfileSettingsPath]).
func ProfileMCPPath(sessionRoot string) string {
	return filepath.Join(sessionRoot, ProfileSettingsDir, ProfileMCPFile)
}
