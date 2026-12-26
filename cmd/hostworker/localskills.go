package main

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// wrapperConfigBytes bounds what is read of a CLI wrapper script to find the config folder it selects.
const wrapperConfigBytes = 64 << 10

// wrapperConfigDir finds the config folder a CLI wrapper such as claude-work exports for its CLI.
var wrapperConfigDir = regexp.MustCompile(`(?:CLAUDE_CONFIG_DIR|CODEX_HOME)=["']?([^"'\s;]+)`)

// localSkillRoots returns the skill folders of every Claude and Codex account of this computer (IMPL-085, D-195 item 11): the config
// folders in the home directory (.claude, .claude-work, .codex, .codex-work and the like, without backups), the shared
// ~/.agents/skills, the folders the environment selects and the accounts of the provider logins registry, which is only read. Only
// the skills folder inside each config folder is walked later; nothing else in it is opened. complete is false when a listing or a
// wrapper could not be read: what was not found then is not taken for gone, so the sync removes nothing (IMPL-085 review F09).
func localSkillRoots(home string, logins *hostworker.LoginRegistry) func() ([]hostworker.LocalSkillRoot, bool) {
	claude, codex := os.Getenv("CLAUDE_CONFIG_DIR"), os.Getenv("CODEX_HOME")
	return func() ([]hostworker.LocalSkillRoot, bool) {
		var roots []hostworker.LocalSkillRoot
		complete := true
		add := func(dir, origin string) {
			if filepath.IsAbs(dir) {
				roots = append(roots, hostworker.LocalSkillRoot{Path: filepath.Join(filepath.Clean(dir), "skills"), Origin: origin})
			}
		}
		if filepath.IsAbs(home) {
			entries, err := os.ReadDir(home)
			if err != nil {
				complete = false
			}
			for _, e := range entries {
				name := e.Name()
				lower := strings.ToLower(name)
				if (strings.HasPrefix(name, ".claude") || strings.HasPrefix(name, ".codex")) && !strings.Contains(lower, "backup") &&
					!strings.HasSuffix(lower, ".json") && (e.IsDir() || e.Type()&os.ModeSymlink != 0) {
					origin := "claude"
					if strings.HasPrefix(name, ".codex") {
						origin = "codex"
					}
					add(filepath.Join(home, name), origin)
				}
			}
			add(filepath.Join(home, ".agents"), "shared")
		}
		add(claude, "claude")
		add(codex, "codex")
		if logins != nil {
			for _, l := range logins.Snapshot().Logins {
				switch l.Kind {
				case providerlogins.KindFolder:
					add(l.Binding.InvokedPath, l.Executor)
				case providerlogins.KindCommand:
					dirs, ok := wrapperConfigDirs(l.Binding.InvokedPath, home)
					complete = complete && ok
					for _, dir := range dirs {
						add(dir, l.Executor)
					}
				}
			}
		}
		return roots, complete
	}
}

// wrapperConfigDirs reads the config folders a wrapper script exports, with $HOME and ~ expanded; a binary or a missing file has none.
// ok is false when the file exists and could not be read: the folders it may select are then unknown.
func wrapperConfigDirs(path, home string) (dirs []string, ok bool) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return nil, errors.Is(err, fs.ErrNotExist)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, wrapperConfigBytes))
	if err != nil {
		return nil, false
	}
	var out []string
	for _, m := range wrapperConfigDir.FindAllStringSubmatch(string(data), 8) {
		dir := m[1]
		if filepath.IsAbs(home) {
			dir = strings.NewReplacer("${HOME}", home, "$HOME", home).Replace(dir)
			if dir == "~" || strings.HasPrefix(dir, "~/") {
				dir = home + dir[1:]
			}
		}
		if filepath.IsAbs(dir) {
			out = append(out, dir)
		}
	}
	return out, true
}
