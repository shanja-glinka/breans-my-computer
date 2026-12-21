package agentlauncher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

// maxProfileSettings bounds the settings file handed to profile-settings; the launcher refuses more
// (PROFILE_MAX in projects/ops/viena/provision.sh). maxProfileMCP bounds the MCP file the same way (IMPL-059 B8d2c).
const (
	maxProfileSettings = 256 << 10
	maxProfileMCP      = 256 << 10
)

// profileSettingsRefused is the root launcher's exit status for a refused profile-settings call.
const profileSettingsRefused = 126

// profileSettingsInput is the private stdin of profile-settings: one JSON object whose members are the settings and,
// when the launch has MCP servers, the MCP configuration (IMPL-059 B8d2c). Each member is one JSON object.
type profileSettingsInput struct {
	Settings json.RawMessage `json:"settings"`
	MCP      json.RawMessage `json:"mcp,omitempty"`
}

// ProfileSettings writes the Claude settings of a worker profile, and its MCP configuration when mcp is not empty, into
// the session root of sessionRoot through the root launcher (IMPL-059 B8d2a, B8d2c): `profile-settings --session-root R
// --cli C --principal P`, with {"settings": ..., "mcp": ...} on the private stdin, never in argv or the environment.
// cliFolder must be the CLI folder of that session root and principal a Claude principal; the launcher checks both and
// refuses anything else (exit 126, reported as a refusal). The launcher has no busy status for this verb.
func (l *Launcher) ProfileSettings(ctx context.Context, sessionRoot, cliFolder, principal string, settings, mcp []byte) error {
	if principal == "" || !l.underSessions(sessionRoot) || !l.underSessions(cliFolder) || !strings.HasPrefix(cliFolder, sessionRoot+"/") {
		return errors.New("agent isolation: profile settings need a principal and a folder in their session root")
	}
	if len(settings) == 0 || len(settings) > maxProfileSettings || len(mcp) > maxProfileMCP {
		return errors.New("agent isolation: profile settings have an invalid size")
	}
	var shape map[string]json.RawMessage
	if json.Unmarshal(settings, &shape) != nil || len(shape) == 0 {
		return errors.New("agent isolation: profile settings are not a JSON object")
	}
	var mcpShape map[string]json.RawMessage
	if len(mcp) > 0 && (json.Unmarshal(mcp, &mcpShape) != nil || mcpShape == nil) {
		return errors.New("agent isolation: profile MCP configuration is not a JSON object")
	}
	stdin, err := json.Marshal(profileSettingsInput{Settings: settings, MCP: mcp})
	if err != nil {
		return errors.New("agent isolation: profile settings are not JSON")
	}
	ctx, cancel := context.WithTimeout(ctx, loginAccessTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.sudo, "-n", l.launcher, "profile-settings", "--session-root", sessionRoot, "--cli", cliFolder, "--principal", principal) //nolint:gosec // deployment-configured sudo and launcher; the launcher validates every argument
	cmd.Env, cmd.Dir = []string{"PATH=/usr/bin:/bin"}, "/"
	cmd.Stdin = bytes.NewReader(stdin)
	err = cmd.Run()
	if err == nil {
		return nil
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		if exit.ExitCode() == profileSettingsRefused {
			return errors.New("agent isolation: profile settings refused")
		}
		return fmt.Errorf("agent isolation: profile settings failed (exit %d)", exit.ExitCode())
	}
	return errors.New("agent isolation: profile settings not run")
}

// InstallProfileSettings implements [ports.WorkSessionIsolation]. The session root is the parent of the
// work folder dir (the root that Share opens to the agent group), and its CLI folder is the .claude of the
// session home, the folder a Claude session runs in.
func (w WorkSessions) InstallProfileSettings(ctx context.Context, dir, principal string, settings, mcp []byte) error {
	root := filepath.Dir(filepath.Clean(dir))
	return w.L.ProfileSettings(ctx, root, filepath.Join(root, "home", profileCLIFolder(principal)), principal, settings, mcp)
}

// profileCLIFolder names the CLI folder of a session home that a profile record belongs to: .codex for a Codex principal, .claude
// otherwise (IMPL-059 B8 audit Assignment, the root accepts both kinds of principal).
func profileCLIFolder(principal string) string {
	if strings.HasSuffix(principal, "-codex") {
		return ".codex"
	}
	return ".claude"
}
