package claudesession

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// ThreadDir is the directory where Claude Code, run with env in cwd, keeps the files of its sessions; "" when either is unknown.
func ThreadDir(env []string, cwd string) string {
	projects, err := (&server{env: env}).projectsDir()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = resolved
	}
	return filepath.Join(projects, escapeCwd(cwd))
}

// ThreadFiles returns only the named session's journal and attachment directory.
func ThreadFiles(env []string, cwd, id string) []string {
	if cwd == "" || !safeID(id) {
		return nil
	}
	dir, err := (&server{env: env}).journalPath(cwd, id)
	if err != nil || !filepath.IsAbs(dir) {
		return nil
	}
	return []string{dir, filepath.Join(filepath.Dir(dir), id)}
}

// prepareHandsSkills creates a plugin whose only component is a snapshot of the configured skills.
func prepareHandsSkills(plugin string, roots []string) error {
	if err := os.RemoveAll(plugin); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(plugin, ".claude-plugin"), 0o700); err != nil {
		return err
	}
	if err := writeSecret(filepath.Join(plugin, ".claude-plugin", "plugin.json"), []byte(`{"name":"`+skillPluginName+`"}`)); err != nil {
		return err
	}
	skills := filepath.Join(plugin, "skills")
	if err := os.Mkdir(skills, 0o700); err != nil {
		return err
	}
	seen := make(map[string]bool)
	for _, path := range roots {
		if !filepath.IsAbs(path) {
			return errors.New("claude skill root must be absolute")
		}
		err := projectSkills(path, skills, seen)
		if err != nil {
			return err
		}
	}
	return nil
}

// projectSkills copies named skill directories from one configured root.
func projectSkills(path, destination string, seen map[string]bool) error {
	source, err := os.OpenRoot(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = source.Close() }()
	return projectSkillDirs(source, ".", destination, seen, 4)
}

// projectSkillDirs looks through grouping directories at the same depth as the local skill catalogue.
func projectSkillDirs(source *os.Root, path, destination string, seen map[string]bool, depth int) error {
	entries, err := fs.ReadDir(source.FS(), filepath.ToSlash(path))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || skipSkillComponent(name) || !entry.IsDir() && entry.Type()&fs.ModeSymlink == 0 {
			continue
		}
		child := filepath.Join(path, name)
		copied := false
		if !seen[name] {
			copied, err = projectSkill(source, child, filepath.Join(destination, name))
			if err != nil {
				return err
			}
			if copied {
				seen[name] = true
			}
		}
		if !copied && depth > 1 && entry.IsDir() {
			if err := projectSkillDirs(source, child, destination, seen, depth-1); err != nil {
				return err
			}
		}
	}
	return nil
}

func projectSkill(source *os.Root, name, destination string) (bool, error) {
	info, err := source.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	skill, err := source.OpenRoot(name)
	if err != nil {
		if info.Mode()&fs.ModeSymlink != 0 || errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer func() { _ = skill.Close() }()
	marker, err := skill.Lstat("SKILL.md")
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || !marker.Mode().IsRegular() {
		return false, err
	}
	err = fs.WalkDir(skill.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != "." && skipSkillComponent(entry.Name()) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		target := filepath.Join(destination, filepath.FromSlash(path))
		if entry.IsDir() {
			return os.Mkdir(target, 0o700)
		}
		return projectSkillFile(skill, path, target, entry)
	})
	return err == nil, err
}

func skipSkillComponent(name string) bool {
	switch strings.ToLower(name) {
	case ".claude", ".claude-plugin", ".git", ".lsp.json", ".mcp.json", "agents", "commands", "hooks", "node_modules", "__pycache__":
		return true
	default:
		return false
	}
}

// projectSkillFile copies only a regular file. Source-relative links cannot escape the skill root.
func projectSkillFile(skill *os.Root, path, target string, entry fs.DirEntry) error {
	if !entry.Type().IsRegular() && entry.Type()&fs.ModeSymlink == 0 {
		return nil
	}
	info, err := skill.Stat(path)
	if err != nil && entry.Type()&fs.ModeSymlink != 0 {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return err
	}
	in, err := skill.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	info, err = in.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return err
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600|info.Mode().Perm()&0o100) //nolint:gosec // G304: fs.WalkDir supplies relative names in the newly created private plugin tree. O_EXCL refuses existing targets.
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}
