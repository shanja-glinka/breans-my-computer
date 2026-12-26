package codexappserver

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

type nativeSkill struct {
	Path    string `json:"path"`
	Scope   string `json:"scope"`
	Enabled *bool  `json:"enabled"`
}

// configureNativeSkills keeps the provider's own skills and the exact files the host projected.
// The home directory doubles as the working directory. Codex discovers .agents/skills there as
// repository skills even with a private HOME and CODEX_HOME, including when extraRoots is empty.
func configureNativeSkills(ctx context.Context, call func(context.Context, string, any, any) error, cwd, private string, roots []string) error {
	selected := make(map[string]bool)
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			path, err := filepath.EvalSymlinks(filepath.Join(root, entry.Name(), "SKILL.md"))
			if err != nil {
				return err
			}
			selected[path] = true
		}
	}
	if len(roots) != 0 {
		if err := call(ctx, "skills/extraRoots/set", map[string][]string{"extraRoots": roots}, nil); err != nil {
			return err
		}
	}
	for retried := false; ; retried = true {
		var inventory struct {
			Data []struct {
				Skills []nativeSkill `json:"skills"`
			} `json:"data"`
		}
		if err := call(ctx, "skills/list", map[string]any{"cwds": []string{cwd}, "forceReload": true}, &inventory); err != nil {
			return err
		}
		if len(inventory.Data) != 1 || inventory.Data[0].Skills == nil {
			return errors.New("codex hands requires a complete skill inventory")
		}
		disabled := make([]map[string]any, 0)
		changed := false
		for _, skill := range inventory.Data[0].Skills {
			if !filepath.IsAbs(skill.Path) || skill.Enabled == nil || skill.Scope == "" {
				return errors.New("codex hands received an incomplete skill")
			}
			if skill.Scope == "system" {
				continue
			}
			allowed := selected[skill.Path]
			if !allowed {
				disabled = append(disabled, map[string]any{"path": skill.Path, "enabled": false})
			}
			changed = changed || *skill.Enabled != allowed
		}
		if !changed {
			return nil
		}
		profile, err := filepath.EvalSymlinks(private)
		if err != nil || retried || !filepath.IsAbs(profile) {
			return errors.New("codex hands could not isolate the selected skills")
		}
		owner, err := filepath.EvalSymlinks(cwd)
		if err != nil || profile == owner || profile == filepath.Join(owner, ".codex") {
			return errors.New("codex hands requires a private profile")
		}
		// A kept private profile may still disable a skill that the owner just turned on.
		// Replace the entire list there in one request. Verify the effective list before opening a thread.
		params := map[string]any{
			"filePath": filepath.Join(profile, "config.toml"), "keyPath": "skills.config",
			"value": disabled, "mergeStrategy": "replace",
		}
		if err := call(ctx, "config/value/write", params, nil); err != nil {
			return err
		}
	}
}
