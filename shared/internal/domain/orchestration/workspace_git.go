package orchestration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// gitTimeout bounds one question to Git; the answer is read from a local file.
const gitTimeout = 10 * time.Second

// repoCfg is what Git says about one repository of the folder: its git directory, the configuration files that make up its
// effective configuration (the repository file and every file it includes), and the directory core.hooksPath names.
type repoCfg struct {
	// gitDir is the git directory, "" when .git points nowhere usable.
	gitDir string
	// files are the configuration files read, absolute and clean.
	files []string
	// hooksDir is the directory of core.hooksPath resolved the way Git resolves it, or "" when the key is not set.
	hooksDir string
	// unusable is set when a .git pointer file names a git directory that does not exist (or is not a directory): the turn
	// could create it, and Git would then use configuration and hooks nobody checked. A writable folder with one is refused.
	unusable bool
	// opaque is set when the effective configuration could not be read with its repository context: a half-made .git whose
	// file includes other files (or includes them under a condition, which only a repository context can evaluate). What it
	// includes cannot be protected, so a writable folder with one is refused.
	opaque bool
}

// gitConfigEnv is the whole environment Git runs with when the folder's configuration is read: no GIT_* variable of the host,
// no system or global configuration, no home. Reading configuration executes nothing, but the answer must be the repository's.
func gitConfigEnv() []string {
	return []string{
		"PATH=/usr/bin:/bin:/usr/local/bin:/opt/homebrew/bin", "HOME=/nonexistent", "XDG_CONFIG_HOME=/nonexistent",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C",
	}
}

// repoConfig asks Git for the effective configuration of the repository whose .git entry is dotGit (a directory, or a file
// "gitdir: <path>" of a worktree or submodule): `git --git-dir=<dir> config --local --includes --show-origin -z --list`.
// Git's own parser is used because a hand-written one disagrees with it (comments after a value, quoting, includes). The
// relative core.hooksPath is resolved against the working tree, the way Git runs hooks. A form that cannot be protected, a
// Git that cannot be run or that rejects the file is an error: the folder is not used (closed refusal). folder is the checked
// real path of the folder.
func repoConfig(dotGit, folder string) (repoCfg, error) {
	info, err := os.Lstat(dotGit)
	if err != nil {
		return repoCfg{}, nil //nolint:nilerr // vanished during the scan: nothing to protect
	}
	worktree := filepath.Dir(dotGit)
	gitDir := dotGit
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		return repoCfg{}, fmt.Errorf("%w: .git is a link", ErrWorkspaceProfile)
	case info.Mode().IsRegular():
		raw, rerr := os.ReadFile(dotGit) //nolint:gosec // the .git file of the checked folder
		if rerr != nil || len(raw) > 4096 {
			return repoCfg{}, fmt.Errorf("%w: .git file unreadable", ErrWorkspaceProfile)
		}
		target, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir:")
		if !ok {
			return repoCfg{}, fmt.Errorf("%w: .git file is not a gitdir pointer", ErrWorkspaceProfile)
		}
		target = strings.TrimSpace(target)
		if !filepath.IsAbs(target) {
			target = filepath.Join(worktree, target)
		}
		gitDir = filepath.Clean(target)
	case !info.IsDir():
		return repoCfg{}, fmt.Errorf("%w: .git is neither a directory nor a file", ErrWorkspaceProfile)
	}
	if resolved, rerr := filepath.EvalSymlinks(gitDir); rerr == nil {
		gitDir = resolved
	} else {
		// A pointer to a missing directory: Git finds no repository there now, but the turn may make one.
		return repoCfg{unusable: true}, nil //nolint:nilerr // reported through unusable
	}
	if st, serr := os.Stat(gitDir); serr != nil || !st.IsDir() { //nolint:gosec // gitDir is symlink-resolved above and only stat-ed here; it is never read or written
		return repoCfg{unusable: true}, nil //nolint:nilerr // see above
	}
	out, opaque, err := gitList(gitDir)
	if err != nil {
		return repoCfg{}, err
	}
	cfg := repoCfg{gitDir: gitDir, opaque: opaque}
	hooks, set := "", false
	// With -z each entry is "<origin>\0<key>\n<value>\0" (a key without a value has no newline).
	parts := bytes.Split(out, []byte{0})
	for i := 0; i+1 < len(parts); i += 2 {
		origin, entry := string(parts[i]), string(parts[i+1])
		if file, ok := strings.CutPrefix(origin, "file:"); ok {
			file = filepath.Clean(file)
			if !filepath.IsAbs(file) {
				file = filepath.Join(gitDir, file)
			}
			if !containsString(cfg.files, file) {
				cfg.files = append(cfg.files, file)
			}
		}
		key, value, _ := strings.Cut(entry, "\n")
		if key == "core.hookspath" {
			hooks, set = value, true
		}
	}
	// The repository's own file is always among the files, even when it holds no entry yet.
	if own := filepath.Join(gitDir, "config"); !containsString(cfg.files, own) {
		cfg.files = append(cfg.files, own)
	}
	if !set || hooks == "" {
		return cfg, nil
	}
	if strings.HasPrefix(hooks, "~") {
		return repoCfg{}, fmt.Errorf("%w: core.hooksPath uses a home expansion", ErrWorkspaceProfile)
	}
	if !filepath.IsAbs(hooks) {
		hooks = filepath.Join(worktree, hooks)
	}
	hooks = resolveLoose(filepath.Clean(hooks))
	if within(hooks, folder) {
		// The hooks directory is the folder or holds it: Git would run any executable of the folder as a hook.
		return repoCfg{}, fmt.Errorf("%w: core.hooksPath covers the folder", ErrWorkspaceProfile)
	}
	cfg.hooksDir = hooks
	return cfg, nil
}

// gitList runs the configuration listing of one git directory and returns its raw -z output. A directory that Git does not
// accept as a repository (an empty or half-made .git, which becomes one as soon as the turn adds HEAD, objects and refs) is read as
// the plain configuration file it holds, so what that file names (core.hooksPath) is protected before it counts. Without the
// repository context the includes of such a file cannot be followed (a condition like gitdir: needs it), so a file that has any
// include or includeIf is reported opaque, and the caller refuses a writable folder with it.
func gitList(gitDir string) (out []byte, opaque bool, err error) {
	git, err := gitBinary()
	if err != nil {
		return nil, false, err
	}
	out, err = runGit(git, "--git-dir="+gitDir, "config", "--local", "--includes", "--show-origin", "-z", "--list")
	if _, isExit := errors.AsType[*exec.ExitError](err); err == nil || !isExit {
		return out, false, gitFailure(err)
	}
	file := filepath.Join(gitDir, "config")
	info, serr := os.Lstat(file) //nolint:gosec // the configuration file of a git directory of the checked folder
	switch {
	case errors.Is(serr, os.ErrNotExist):
		return nil, false, nil // not a repository and nothing configured in it
	case serr != nil || !info.Mode().IsRegular():
		return nil, false, gitFailure(err)
	}
	out, err = runGit(git, "config", "--file", file, "--no-includes", "--show-origin", "-z", "--list")
	if err != nil {
		return nil, false, gitFailure(err)
	}
	return out, hasIncludeDirective(out), nil
}

// hasIncludeDirective reports whether a -z listing holds an include or includeIf key.
func hasIncludeDirective(listing []byte) bool {
	parts := bytes.Split(listing, []byte{0})
	for i := 1; i < len(parts); i += 2 {
		key, _, _ := bytes.Cut(parts[i], []byte{'\n'})
		lower := strings.ToLower(string(key))
		if strings.HasPrefix(lower, "include.") || strings.HasPrefix(lower, "includeif.") {
			return true
		}
	}
	return false
}

// gitBinary finds Git: the host's PATH first, then the places a pinned PATH may know.
func gitBinary() (string, error) {
	if git, err := exec.LookPath("git"); err == nil {
		return git, nil
	}
	for _, candidate := range []string{"/usr/bin/git", "/opt/homebrew/bin/git", "/usr/local/bin/git", "/bin/git"} {
		if st, serr := os.Stat(candidate); serr == nil && !st.IsDir() {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%w: git is not available to read the repository configuration", ErrWorkspaceProfile)
}

// runGit runs one read-only question to Git in the cleaned environment.
func runGit(git string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, git, args...) //nolint:gosec // callers pass fixed arguments
	cmd.Env = gitConfigEnv()
	cmd.Dir = "/"
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, &exec.ExitError{}
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

// gitFailure turns a failed question into the refusal of the folder; nil stays nil.
func gitFailure(err error) error {
	if err == nil {
		return nil
	}
	if _, isExit := errors.AsType[*exec.ExitError](err); isExit {
		return fmt.Errorf("%w: git rejected the repository configuration", ErrWorkspaceProfile)
	}
	return fmt.Errorf("%w: git could not be run: %w", ErrWorkspaceProfile, err)
}

// resolveLoose resolves symbolic links in the longest existing prefix of path and keeps the rest as written.
func resolveLoose(path string) string {
	rest := ""
	for p := path; ; p = filepath.Dir(p) {
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(resolved, rest)
		}
		if p == filepath.Dir(p) {
			return path
		}
		rest = filepath.Join(filepath.Base(p), rest)
	}
}

// containsString reports whether list holds s.
func containsString(list []string, s string) bool {
	return slices.Contains(list, s)
}
