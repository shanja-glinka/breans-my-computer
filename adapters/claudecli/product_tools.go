package claudecli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/safefile"
)

func prepareProductTools(t *ports.Turn, webSearch bool) (func(), error) {
	t.MCPConfigFile = filepath.Join(t.Workdir, ".breans-mcp.json")
	t.NativeSettingsFile = filepath.Join(t.Workdir, ".breans-native.json")
	cleanupMountpoint := func() {}
	if t.NativeTools {
		var err error
		cleanupMountpoint, err = prepareNativeSandboxMountpoint(t.Workdir)
		if err != nil {
			return nil, err
		}
	}
	cleanup := func() {
		_ = os.Remove(t.MCPConfigFile)
		_ = os.Remove(t.NativeSettingsFile)
		cleanupMountpoint()
	}
	servers := map[string]any{"breans": map[string]any{"type": "http", "url": t.MCPAddress, "headers": map[string]string{"Authorization": "Bearer " + t.MCPToken}}}
	allow := []string{"mcp__breans__*"}
	if webSearch {
		allow = append(allow, "WebSearch")
	}
	if t.ComputerHelpAddress != "" {
		servers["breans_computer"] = computerHelpConfig(t.ComputerHelpAddress, t.ComputerHelpToken)
		allow = append(allow, "mcp__breans_computer__computer_help")
	}
	if t.PersonalRoleMCPAddress != "" {
		servers[ports.PersonalRoleMCPName] = personalRoleMCPServer(*t)
		allow = append(allow, personalRoleAllowedTools(*t)...)
	}
	settings := map[string]any{"permissions": map[string]any{"allow": allow, "deny": noFiles()}, "disableAllHooks": true}
	config := map[string]any{"mcpServers": servers}
	if t.NativeTools {
		denied := []string{"/proc", "/run", t.Home, t.MCPConfigFile}
		// A bound run's CLI folder holds the session copy of the login, its journal the history.
		for _, path := range []string{t.CredentialHome, t.CLIHome, t.Journal} {
			if path != "" {
				denied = append(denied, path)
			}
		}
		deny := []string{}
		for _, path := range denied {
			if path != "" {
				deny = append(deny, "Read(//"+strings.TrimPrefix(path, "/")+"/**)")
			}
		}
		deny = append(deny, "Read(//"+strings.TrimPrefix(t.MCPConfigFile, "/")+")")
		nativeAllow := []string{"Read(//" + strings.TrimPrefix(t.Workdir, "/") + "/**)", "mcp__breans__*"}
		if webSearch {
			nativeAllow = append(nativeAllow, "WebSearch")
		}
		settings["permissions"] = map[string]any{"blockReadsOutsideWorkingDirectories": true, "allow": nativeAllow, "deny": deny}
		settings["sandbox"] = map[string]any{"enabled": true, "failIfUnavailable": true, "allowUnsandboxedCommands": false, "autoAllowBashIfSandboxed": true, "excludedCommands": []string{}, "filesystem": map[string]any{"denyRead": denied, "allowWrite": []string{}, "denyWrite": []string{t.Workdir}}, "network": map[string]any{"allowedDomains": []string{}, "allowAllUnixSockets": false}}
	}
	for path, value := range map[string]any{t.MCPConfigFile: config, t.NativeSettingsFile: settings} {
		raw, err := json.Marshal(value)
		if err != nil {
			cleanup()
			return nil, err
		}
		if err := safefile.Write(path, raw, 0o600); err != nil {
			cleanup()
			return nil, err
		}
	}
	return cleanup, nil
}

// prepareProfile writes the personal deny profile file of a non-catalogue turn (D-92 item 8). Its
// disableAllHooks setting is loaded with --settings, while --setting-sources "" keeps the owner's
// user, project and local settings out of the run. The file lives in the turn workdir and is removed
// with the turn. The disableAllHooks setting does not reach managed (policy) hooks of Claude 2.1.293
// (checked there; not re-checked on 2.1.325 or 2.1.326),
// so the turn is refused before anything is written while a managed settings source may declare hooks.
func prepareProfile(ctx context.Context, t *ports.Turn, managed managedSettingsSources) (func(), error) {
	if err := managedHooksRefusal(ctx, managed); err != nil {
		return nil, err
	}
	t.NativeSettingsFile = filepath.Join(t.Workdir, ".breans-profile.json")
	if t.PersonalRoleMCPAddress != "" {
		t.MCPConfigFile = filepath.Join(t.Workdir, ".breans-profile-mcp.json")
	}
	cleanup := func() {
		_ = os.Remove(t.NativeSettingsFile)
		if t.MCPConfigFile != "" {
			_ = os.Remove(t.MCPConfigFile)
		}
	}
	raw, err := json.Marshal(map[string]any{"disableAllHooks": true, "permissions": map[string]any{"deny": noFiles()}})
	if err != nil {
		return nil, err
	}
	if err := safefile.Write(t.NativeSettingsFile, raw, 0o600); err != nil {
		cleanup()
		return nil, err
	}
	if t.PersonalRoleMCPAddress != "" {
		config, err := json.Marshal(map[string]any{"mcpServers": map[string]any{ports.PersonalRoleMCPName: personalRoleMCPServer(*t)}})
		if err != nil {
			cleanup()
			return nil, err
		}
		if err := safefile.Write(t.MCPConfigFile, config, 0o600); err != nil {
			cleanup()
			return nil, err
		}
	}
	return cleanup, nil
}

// mountpointMode is the mode of a created placeholder. A directory loses only
// the setgid bit, which a setgid parent gives it; a file keeps its full mode.
func mountpointMode(info os.FileInfo) os.FileMode {
	if info.IsDir() {
		return info.Mode() &^ os.ModeSetgid
	}
	return info.Mode()
}

// prepareNativeSandboxMountpoint creates only ephemeral mount targets needed by
// Claude 2.1.293's READ sandbox (checked there only). A regular .git prevents its protected
// Git-child mounts. The remaining targets mirror the pinned SDK's default
// protected cwd paths, plus scripts and .github. No write policy is widened.
// Existing regular files/directories are preserved; the .claude parent must be
// a directory. Symlinks and special types are refused, including that parent.
// Cleanup only closes descriptors; the workspace owner removes placeholders
// during its complete per-attempt teardown, including preparation failures.
func prepareNativeSandboxMountpoint(workdir string) (func(), error) {
	root, err := os.OpenRoot(workdir)
	if err != nil {
		return nil, fmt.Errorf("open native sandbox workspace: %w", err)
	}
	var held []*os.File
	var children []*os.Root
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			for _, file := range held {
				_ = file.Close()
			}
			for _, child := range children {
				_ = child.Close()
			}
			_ = root.Close()
		})
	}
	prepare := func(base *os.Root, name string, directory, parent bool) error {
		var file *os.File
		if directory {
			err = base.Mkdir(name, 0o700)
		} else {
			file, err = base.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		}
		if errors.Is(err, os.ErrExist) {
			info, inspectErr := base.Lstat(name)
			if inspectErr != nil || (!info.IsDir() && !info.Mode().IsRegular()) || (parent && !info.IsDir()) {
				return fmt.Errorf("native sandbox mountpoint %s type: %w", name, os.ErrInvalid)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("prepare native sandbox mountpoint %s: %w", name, err)
		}
		if directory {
			file, err = base.Open(name)
		}
		if err != nil {
			return fmt.Errorf("hold native sandbox mountpoint %s: %w", name, err)
		}
		created, statErr := file.Stat()
		current, pathErr := base.Lstat(name)
		mode := os.FileMode(0o600)
		if directory {
			mode = os.ModeDir | 0o700
		}
		if statErr != nil || pathErr != nil || !os.SameFile(created, current) || mountpointMode(created) != mode || (!directory && created.Size() != 0) {
			_ = file.Close()
			return fmt.Errorf("native sandbox mountpoint %s changed during preparation: %w", name, os.ErrInvalid)
		}
		// Never unlink a pathname after a metadata check: a replacement could be removed.
		held = append(held, file)
		return nil
	}
	for _, target := range []struct {
		name      string
		directory bool
	}{
		{".git", false},
		{".gitconfig", false},
		{".gitmodules", false},
		{".bashrc", false},
		{".bash_profile", false},
		{".zshrc", false},
		{".zprofile", false},
		{".profile", false},
		{".ripgreprc", false},
		{".mcp.json", false},
		{"scripts", true},
		{".github", true},
		{".vscode", true},
		{".idea", true},
		{".claude", true},
	} {
		if err := prepare(root, target.name, target.directory, target.name == ".claude"); err != nil {
			cleanup()
			return nil, err
		}
	}
	// Pin the already type-checked parent before creating children. Subsequent
	// operations resolve from this descriptor, never through a replaceable parent
	// pathname or symlink. Bracket opening with exact directory identity checks.
	parent, err := root.Lstat(".claude")
	if err != nil || !parent.IsDir() {
		cleanup()
		return nil, fmt.Errorf("native sandbox parent type: %w", os.ErrInvalid)
	}
	child, err := root.OpenRoot(".claude")
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("open native sandbox parent: %w", err)
	}
	children = append(children, child)
	opened, openErr := child.Stat(".")
	current, pathErr := root.Lstat(".claude")
	if openErr != nil || pathErr != nil || !current.IsDir() || !os.SameFile(parent, opened) || !os.SameFile(parent, current) {
		cleanup()
		return nil, fmt.Errorf("native sandbox parent changed during preparation: %w", os.ErrInvalid)
	}
	for _, name := range []string{"commands", "agents"} {
		if err := prepare(child, name, true, false); err != nil {
			cleanup()
			return nil, err
		}
	}
	current, pathErr = root.Lstat(".claude")
	if pathErr != nil || !current.IsDir() || !os.SameFile(parent, current) {
		cleanup()
		return nil, fmt.Errorf("native sandbox parent changed after child preparation: %w", os.ErrInvalid)
	}
	return cleanup, nil
}
