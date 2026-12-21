package claudecli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// managedSettingsSources are the managed (policy) settings of a host that Claude Code loads with the highest
// precedence: one settings file and its drop-in directory.
type managedSettingsSources struct{ File, Dir string }

// managedSources returns the managed settings this executor checks before a profile turn: the configured
// sources, or the host defaults when none are configured. Only tests configure them.
func (e *Executor) managedSources() managedSettingsSources {
	if e.cfg.managed == (managedSettingsSources{}) {
		return defaultManagedSettings()
	}
	return e.cfg.managed
}

// defaultManagedSettings returns the managed settings locations of Claude Code on macOS and on Linux and WSL.
// The pinned hosts run only on these systems; any other system takes the Linux location.
func defaultManagedSettings() managedSettingsSources {
	if runtime.GOOS == "darwin" {
		dir := "/Library/Application Support/ClaudeCode"
		return managedSettingsSources{File: filepath.Join(dir, "managed-settings.json"), Dir: filepath.Join(dir, "managed-settings.d")}
	}
	return managedSettingsSources{File: "/etc/claude-code/managed-settings.json", Dir: "/etc/claude-code/managed-settings.d"}
}

// managedHooksRefusal fails closed when a managed settings source may run hooks in a profile turn. Claude 2.1.293
// (checked there; not re-checked on 2.1.325 or 2.1.326) does not disable managed hooks with --settings
// disableAllHooks, so the turn may not start while one is
// possible. An absent source passes. The settings file and every entry of the drop-in directory must be readable
// and parse as a JSON object without a hooks key; anything else refuses, so an unknown or unreadable policy is
// never assumed harmless. Errors name the source path only, never its content. A cancelled turn returns its context error before the next file is read.
func managedHooksRefusal(ctx context.Context, src managedSettingsSources) error {
	if err := checkManagedFile(ctx, src.File); err != nil {
		return err
	}
	return checkManagedDir(ctx, src.Dir)
}

// checkManagedFile refuses an existing settings path that is not a readable settings file.
func checkManagedFile(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("managed Claude settings unavailable: %w", err)
	}
	if info.IsDir() {
		return fmt.Errorf("managed Claude settings %s is a directory", path)
	}
	return checkManagedSettings(ctx, path)
}

// checkManagedDir refuses an existing drop-in path whose entries are not all readable settings files.
func checkManagedDir(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("managed Claude settings directory unavailable: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("managed Claude settings directory %s is not a directory", path)
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return fmt.Errorf("managed Claude settings directory unreadable: %w", err)
	}
	for _, entry := range entries {
		if err := checkManagedSettings(ctx, filepath.Join(path, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

// checkManagedSettings refuses a settings file that cannot be read, does not parse as a JSON object, or declares
// hooks or enabled plugins. A top-level null is not an object; a key with a null value declares nothing. The parser
// message is dropped: it can quote file content.
func checkManagedSettings(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := os.ReadFile(path) //nolint:gosec // a managed settings file or a drop-in entry of the host's fixed managed locations
	if err != nil {
		return fmt.Errorf("managed Claude settings unreadable: %w", err)
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(raw, &settings); err != nil || settings == nil {
		return fmt.Errorf("managed Claude settings %s is not a JSON object", path)
	}
	// hooks run directly; enabledPlugins keep their hooks under the managed-only restriction of Claude 2.1.293 (checked there; not re-checked on 2.1.325 or 2.1.326).
	for _, key := range []string{"hooks", "enabledPlugins"} {
		if value := bytes.TrimSpace(settings[key]); len(value) > 0 && !bytes.Equal(value, []byte("null")) {
			return fmt.Errorf("managed Claude settings %s declare %s", path, key)
		}
	}
	return nil
}
