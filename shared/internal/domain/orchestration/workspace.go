package orchestration

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// ErrWorkspaceProfile reports a work folder profile that cannot be applied: an unknown mode, a path that is not absolute
// and clean, a session area that overlaps the folder, or a denied path that overlaps it. A turn with such a profile is
// never started (IMPL-067 B4 item 11).
var ErrWorkspaceProfile = errors.New("work folder profile invalid")

// ErrWorkspaceChanged reports that the work folder no longer names the directory the host checked: it was replaced, moved or
// turned into a link between the check and the start of the CLI, or while the CLI ran. The turn is stopped and its result is
// not used (IMPL-067 B4 item 10, N5).
var ErrWorkspaceChanged = errors.New("work folder changed")

// guardInterval is how often a running turn re-checks its folder. The check is two system calls.
const guardInterval = 50 * time.Millisecond

// WorkMCP is one MCP server a Work turn is granted, with the exact tools its allow-list names (D-113 item 4). The
// definition is read from the host's own configuration; the CLI receives secrets only through the named environment
// variables, never through argv.
type WorkMCP struct {
	// Name is the server name in capability names ("devops").
	Name string
	// Command and Args start the stdio server.
	Command string
	Args    []string
	// Env are the NAME=value pairs the server needs, taken from the host's own configuration at the turn. They reach the server
	// through the CLI's environment or its private MCP file, never through argv, a log or a receipt.
	Env []string
	// Tools are the exact tool names allowed for this turn.
	Tools []string
}

// WorkspaceProfile is the filesystem profile of one Work turn on the owner's computer (D-113): the CLI runs with the
// work folder as its directory, and its shell (and file tools) read, or read and write, only that folder and a writable
// session area outside it. Everything else, the CLI's own homes included, is closed. The host fills it from the freshly
// checked real path of the folder; the adapters render it for their CLI.
type WorkspaceProfile struct {
	// Mode is workbridgev1.WorkspaceRead or workbridgev1.WorkspaceWrite, or workbridgev1.WorkspaceNone for a turn that has
	// no folder and only granted MCP tools (then Folder and Session are empty and MCP is not).
	Mode string
	// Folder is the checked real path of the work folder.
	Folder string
	// Session is the writable area of the tools outside the folder: HOME, TMPDIR and the caches live in it (N4).
	Session string
	// ReadRoots are the toolchain roots (for example /opt/homebrew) the tools may read besides the system minimum.
	ReadRoots []string
	// GitReads are paths outside the folder the tools may read and not write besides ReadRoots: the view of the repository
	// of a box and the parts of the repository it links to (IMPL-071, N17). They are no toolchain roots: nothing of them is
	// on the PATH of the tools. Empty for a folder that is no box.
	GitReads []string
	// GitEnv are the variables the view adds to the environment of the tools (GIT_COMMON_DIR and the like); empty with GitReads.
	GitEnv []string
	// Program is the program file of the CLI that runs the turn. The adapter of a CLI that starts itself again inside its own sandbox
	// sets it (Codex on Linux), and the tools may then read this one file. It is no toolchain root: nothing of it is on their PATH.
	Program string
	// DenyPaths can be neither read nor written by the tools: the CLI's homes, the work core data directory, the
	// owner's home and the host's own state.
	DenyPaths []string
	// ReadOnly are the paths inside the folder that the tools may read and not write: hooks, git configuration, CLI and
	// editor configuration (item 11), and the directory of core.hooksPath (N5).
	ReadOnly []string
	// DenyGlobs are patterns relative to the folder that the tools can neither read nor write: hook directories of
	// nested repositories, including ones the turn creates.
	DenyGlobs []string
	// NoWriteGlobs are patterns relative to the folder, matched at any depth, that the tools may read and not write: the
	// configuration directories of the owner's CLIs and editor and the shell-environment file, in nested directories too,
	// including ones the turn creates (item 11, N5).
	NoWriteGlobs []string
	// Verify, when set, re-checks that Folder still names the directory the host checked. The adapter calls it right before the
	// CLI starts and keeps calling it while the CLI runs; a failure stops the turn (item 10, N5). Nil is for tests.
	Verify func() error
	// MCP are the granted MCP servers; empty for a turn without MCP.
	MCP []WorkMCP
	// NativeWorkSkills permits a folderless profile whose app-owned MCP catalog is installed separately by the host. It
	// grants no builtin tool, folder or external MCP capability.
	NativeWorkSkills bool
}

// MCPNameSegment is how Claude Code writes a server name or a tool name inside a tool name `mcp__<server>__<tool>`: every
// character outside letters, digits, "_" and "-" becomes "_" (measured on 2.1.316: the tool "pm2.list" of the server
// "devops-mcp" is offered to the model as mcp__devops-mcp__pm2_list, and only that spelling is matched by a permission rule).
// Two different names can share one segment; such a pair is never granted (see hostworker's MCP listing).
func MCPNameSegment(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, name)
}

// bareServerName reports whether the server name is a bare key in the CLI's settings: letters, digits, "_" and "-".
func bareServerName(name string) bool {
	return name != "" && MCPNameSegment(name) == name
}

// EnvNames are the names of the variables of Env.
func (m WorkMCP) EnvNames() []string {
	names := make([]string, 0, len(m.Env))
	for _, kv := range m.Env {
		name, _, _ := strings.Cut(kv, "=")
		names = append(names, name)
	}
	return names
}

// Writable reports whether the profile lets the tools write the folder.
func (p WorkspaceProfile) Writable() bool { return p.Mode == workbridgev1.WorkspaceWrite }

// Validate checks the shape of the profile; it does not touch the file system.
func (p WorkspaceProfile) Validate() error {
	if p.Mode == workbridgev1.WorkspaceNone {
		if p.Folder != "" || (len(p.MCP) == 0 && !p.NativeWorkSkills) {
			return ErrWorkspaceProfile
		}
		for _, server := range p.MCP {
			if !bareServerName(server.Name) {
				return ErrWorkspaceProfile
			}
		}
		return nil
	}
	if p.Mode != workbridgev1.WorkspaceRead && p.Mode != workbridgev1.WorkspaceWrite {
		return ErrWorkspaceProfile
	}
	for _, path := range slices.Concat([]string{p.Folder, p.Session}, p.ReadRoots, p.GitReads, p.DenyPaths, p.ReadOnly) {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return ErrWorkspaceProfile
		}
	}
	// What the view of a box opens is read only and lies apart: never the folder or the session (both writable), never in
	// them, and never a place the profile denies.
	for _, path := range p.GitReads {
		if within(p.Folder, path) || within(path, p.Folder) || within(p.Session, path) || within(path, p.Session) {
			return ErrWorkspaceProfile
		}
		for _, deny := range p.DenyPaths {
			if within(path, deny) || within(deny, path) {
				return ErrWorkspaceProfile
			}
		}
	}
	for _, kv := range p.GitEnv {
		if name, _, ok := strings.Cut(kv, "="); !ok || !strings.HasPrefix(name, "GIT_") {
			return ErrWorkspaceProfile
		}
	}
	if len(p.GitEnv) > 0 && len(p.GitReads) == 0 {
		return ErrWorkspaceProfile
	}
	if p.Folder == string(filepath.Separator) || p.Session == string(filepath.Separator) || p.Folder == "" || p.Session == "" {
		return ErrWorkspaceProfile
	}
	if within(p.Folder, p.Session) || within(p.Session, p.Folder) {
		return ErrWorkspaceProfile
	}
	for _, deny := range p.DenyPaths {
		if within(deny, p.Folder) || within(p.Folder, deny) || within(deny, p.Session) || within(p.Session, deny) {
			return ErrWorkspaceProfile
		}
	}
	for _, path := range p.ReadOnly {
		if !within(p.Folder, path) {
			return ErrWorkspaceProfile
		}
	}
	for _, server := range p.MCP {
		if !bareServerName(server.Name) {
			return ErrWorkspaceProfile
		}
	}
	for _, glob := range slices.Concat(p.DenyGlobs, p.NoWriteGlobs) {
		if glob == "" || filepath.IsAbs(glob) || strings.Contains(glob, "..") {
			return ErrWorkspaceProfile
		}
	}
	// A toolchain root that holds a denied path would re-open it: the closed read policies let an allowed root win.
	for _, root := range p.ReadRoots {
		for _, deny := range p.DenyPaths {
			if within(root, deny) || within(deny, root) {
				return ErrWorkspaceProfile
			}
		}
	}
	return nil
}

// Guard binds a run to the folder the host checked. It calls Verify now, as the last step before the CLI is started, and
// returns the context the run must use and a finish function the adapter calls with the run's own error when the CLI has
// ended. While the CLI runs a watcher checks again every [guardInterval]; a change cancels the returned context, which stops the
// CLI. finish checks once more and returns [ErrWorkspaceChanged] when any check failed, whatever the run reported: the result of a
// run whose folder moved under it is not used. A profile without Verify guards nothing. The window that remains is the one
// between the last check and the system call that changes the CLI's directory; the watcher bounds what a swap inside it can do
// to the interval, and the sandbox paths name real paths that the swap does not move.
func (p WorkspaceProfile) Guard(ctx context.Context) (context.Context, func(runErr error) error, error) {
	if p.Verify == nil {
		return ctx, func(runErr error) error { return runErr }, nil
	}
	if err := p.Verify(); err != nil {
		return ctx, nil, errors.Join(ErrWorkspaceChanged, err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	var (
		mu      sync.Mutex
		changed error
		once    sync.Once
	)
	done, finished := make(chan struct{}), make(chan struct{})
	note := func(err error) {
		mu.Lock()
		if changed == nil {
			changed = err
		}
		mu.Unlock()
		cancel()
	}
	go func() {
		defer close(finished)
		tick := time.NewTicker(guardInterval)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				if err := p.Verify(); err != nil {
					note(err)
					return
				}
			}
		}
	}()
	finish := func(runErr error) error {
		once.Do(func() { close(done) })
		<-finished
		if err := p.Verify(); err != nil {
			note(err)
		}
		cancel()
		mu.Lock()
		defer mu.Unlock()
		if changed != nil {
			return errors.Join(ErrWorkspaceChanged, changed)
		}
		return runErr
	}
	return runCtx, finish, nil
}

// within reports whether path is dir or lies under it. Both are clean absolute paths.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Within reports whether path is dir or lies under it, for clean absolute paths.
func Within(dir, path string) bool { return within(dir, path) }

// SessionDirs are the directories of the session area, in the order they are made.
func (p WorkspaceProfile) SessionDirs() []string {
	return []string{
		p.Session, filepath.Join(p.Session, "home"), filepath.Join(p.Session, "tmp"), filepath.Join(p.Session, "cache"),
		filepath.Join(p.Session, "go"), filepath.Join(p.Session, "npm"),
	}
}

// ToolEnv is the explicit environment of the tools (N4): HOME, TMPDIR, XDG_CACHE_HOME, GOCACHE and the npm cache are all in
// the session area, outside the folder, whatever the CLI process itself uses.
func (p WorkspaceProfile) ToolEnv() []string {
	return append([]string{
		"PATH=" + p.ToolPath(),
		"LANG=C.UTF-8",
		"HOME=" + filepath.Join(p.Session, "home"),
		"TMPDIR=" + filepath.Join(p.Session, "tmp"),
		"XDG_CACHE_HOME=" + filepath.Join(p.Session, "cache"),
		"GOCACHE=" + filepath.Join(p.Session, "go"),
		"npm_config_cache=" + filepath.Join(p.Session, "npm"),
	}, p.GitEnv...)
}

// ToolPath is the PATH of the tools: the system directories and the bin directory of every read root.
func (p WorkspaceProfile) ToolPath() string {
	dirs := []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin"}
	for _, root := range p.ReadRoots {
		dirs = append(dirs, filepath.Join(root, "bin"))
	}
	return strings.Join(dirs, ":")
}

// WorkspaceProtectedNames are the paths inside the folder, relative to it, that the tools may read and not write: the
// repository's hooks, configuration and submodules, and the configuration that the owner's CLI, editor and shell tooling
// run outside the sandbox (item 11, N5).
func WorkspaceProtectedNames() []string {
	return []string{".git/hooks", ".git/config", ".git/config.worktree", ".git/modules", ".claude", ".codex", ".envrc", ".vscode", ".husky"}
}

// WorkspaceDenyGlobs are the patterns relative to the folder that stay closed in nested repositories (N5). The top-level
// configuration stays readable because Git needs it; a nested one is closed whole.
func WorkspaceDenyGlobs() []string {
	return slices.Concat([]string{"**/.git/hooks", "**/.git/hooks/**", "**/.husky/**", "*/**/.git/config", "**/.git/modules/*/hooks/**", "*/**/.git/modules/*/config"}, WorkspaceNoteGlobs())
}

// WorkspaceSecretGlobs lists the secret filenames hidden from project readers and untrusted launches.
func WorkspaceSecretGlobs() []string {
	return []string{
		".env", ".env.local", ".env.*.local", ".env.development", ".env.test", ".env.staging", ".env.production",
		".netrc", ".npmrc", ".pypirc", "auth.json", "credentials*.json", "id_rsa*", "id_ed25519*",
		"*.pem", "*.key", "*.p12", "*.pfx", "*.kdbx", "*.keystore", "*.jks",
	}
}

// WorkspaceNoteDirNames are the names of the directories that hold the notes of works (IMPL-071 Z7): the one in the folder of a project that is no
// repository, and the one inside the git directory of a repository.
func WorkspaceNoteDirNames() []string { return []string{".breans", ".git/breans"} }

// WorkspaceNoteGlobs are the patterns relative to the folder that stay closed for reading and for writing in every profile (IMPL-071 Z7, r3 A.2):
// the directories of the notes of works, at the top of the folder and at any depth, by the name of the component of the path, so the rule holds
// for an ordinary checkout and for a folder with no git, including a directory that does not exist yet. The note of an earlier work is
// delivered to the team by the work core through the data layer; no turn reads or writes the directory itself. (The view of the repository of a
// box, see package gitview, opens a short list of named files of the git directory, and the directory of the notes is not among them.)
func WorkspaceNoteGlobs() []string {
	var globs []string
	for _, name := range WorkspaceNoteDirNames() {
		globs = append(globs, name, name+"/**", "**/"+name, "**/"+name+"/**")
	}
	return globs
}

// WorkspaceNoWriteGlobs are the patterns relative to the folder, matched at any depth, that the tools may read and not write:
// the owner's CLI and editor configuration directories and the shell-environment file, in nested directories too and in ones
// the turn creates. Their top-level forms are in [WorkspaceProtectedNames]; a nested one would otherwise be written with the
// owner's own tools later (N5, review item 4).
func WorkspaceNoWriteGlobs() []string {
	return []string{"**/.claude", "**/.claude/**", "**/.codex", "**/.codex/**", "**/.vscode", "**/.vscode/**", "**/.envrc", "**/.git/config.worktree"}
}

// Bounds of the scan for nested repositories. The scan looks at every entry of the folder, installed packages included (unless this
// computer installed them), because a repository whose core.hooksPath names a writable directory can sit anywhere. A bound that is reached means the scan did not see
// the whole folder: in write mode that is a refusal, never a guess (review item 22).
const (
	// scanMaxDepth bounds the directory nesting; deeper paths are far beyond what the tools can name.
	scanMaxDepth = 255
	// scanMaxConfigs bounds the nested configurations of tools that are named one by one.
	scanMaxConfigs = 512
	// scanMaxEntries bounds the entries looked at. A web project with its node_modules is about 10^5 entries, a monorepo with
	// several of them about 5*10^5 (measured: 4.4*10^5 entries in 5.5 s cold); more is refused.
	scanMaxEntries = 1_000_000
	// scanMaxRepos bounds the repositories whose configuration Git is asked about.
	scanMaxRepos = 128
)

// covered reports whether path is folder, is named in set, or lies under a directory of the folder that is.
func covered(set map[string]bool, folder, path string) bool {
	for at := path; len(at) > len(folder); at = filepath.Dir(at) {
		if set[at] {
			return true
		}
	}
	return path == folder
}

// ProtectedInside returns the paths inside folder that a turn must not write, found now: the named paths of the top level,
// the hooks, configuration and modules of every repository the scan finds at any depth, the pointer file of every repository whose
// .git is a file (a replaced pointer would send Git to a git directory the turn made, review item 23), the directory of
// core.hooksPath of each repository when it lies inside the folder, and every configuration file those repositories include when it
// lies inside the folder (N5). Git itself reads the configuration (see [repoConfig]); a form it rejects, or a Git that cannot be
// run, is an error and the folder is not used. It is read at every turn. folder is the checked real path.
//
// writable says the turn may write the folder. A scan that could not see everything (a bound reached, a directory it could not
// read, more repositories than it will ask Git about) leaves a hooks directory of an unseen repository unprotected, so for a
// writable folder it is an error and the folder is not used; a read-only folder has nothing to protect and takes what was found.
// Paths come back absolute, clean and sorted.
//
// On Linux the configuration of tools is named at every depth too. The sandboxes there mount over paths that exist, and a pattern of
// [WorkspaceNoWriteGlobs] closes the files it finds, not the directory that holds them, so a new file could be added beside them.
func ProtectedInside(folder string, writable bool) ([]string, error) {
	return protectedInside(folder, writable, scanLimits{depth: scanMaxDepth, entries: scanMaxEntries, repos: scanMaxRepos, nested: runtime.GOOS == "linux"})
}

// scanLimits are the bounds of one scan; tests lower them to reach each one. nested asks for the configuration of tools at every depth.
type scanLimits struct {
	depth, entries, repos int
	nested                bool
}

// toolConfigNames are the names of [WorkspaceProtectedNames] that mean the same in any directory of the folder.
func toolConfigNames() []string { return []string{".claude", ".codex", ".envrc", ".vscode", ".husky"} }

func protectedInside(folder string, writable bool, lim scanLimits) ([]string, error) {
	if !filepath.IsAbs(folder) || filepath.Clean(folder) != folder {
		return nil, ErrWorkspaceProfile
	}
	set := map[string]bool{}
	for _, name := range WorkspaceProtectedNames() {
		set[filepath.Join(folder, name)] = true
	}
	// What this computer itself installed into its copy is not walked again before every turn (D-223 item 5): the record of it lies
	// outside the folder, so a turn cannot add a directory to it.
	installed := projectdeps.Folders(folder)
	var gits []string
	entries, configs := 0, 0
	complete := true
	err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error { //nolint:gosec // the checked real path of the owner's folder; entries are only listed
		if err != nil {
			// A directory that could not be read: what it holds was not seen.
			complete = false
			return nil
		}
		entries++
		if entries > lim.entries {
			complete = false
			return fs.SkipAll
		}
		if d.Name() == ".git" && path != folder {
			// A .git directory or a .git file (a worktree or a submodule points at its git directory through one).
			gits = append(gits, path)
			if d.IsDir() {
				return fs.SkipDir
			}
			// The pointer itself is protected: replaced, it would name a git directory the turn can fill with hooks.
			set[path] = true
			return nil
		}
		if lim.nested && slices.Contains(toolConfigNames(), d.Name()) && d.Type()&fs.ModeSymlink == 0 && !covered(set, folder, path) {
			// The directory is still walked: Claude Code keeps worktrees of its own in .claude, and their git directories need the protection
			// of any other. What a package brought into node_modules is nobody's project to open, and there can be hundreds of them.
			if !strings.Contains(path, "/node_modules/") {
				configs++
				if configs > scanMaxConfigs {
					complete = false
				} else {
					set[path] = true
				}
			}
		}
		if !d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(folder, path)
		if slices.Contains(installed, filepath.ToSlash(rel)) {
			return fs.SkipDir
		}
		if rel != "." && strings.Count(rel, string(filepath.Separator))+1 > lim.depth {
			complete = false
			return fs.SkipDir
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(gits) > lim.repos {
		complete = false
		gits = gits[:lim.repos]
	}
	if !complete && writable {
		return nil, fmt.Errorf("%w: the folder is too large or too deep, or holds a directory that cannot be read, to verify its repositories", ErrWorkspaceProfile)
	}
	for _, git := range gits {
		cfg, err := repoConfig(git, folder)
		if err != nil {
			return nil, err
		}
		if writable && (cfg.unusable || cfg.opaque) {
			return nil, fmt.Errorf("%w: a repository's git directory is missing or its configuration includes files that cannot be followed", ErrWorkspaceProfile)
		}
		if cfg.gitDir == "" {
			continue
		}
		for _, name := range []string{"hooks", "config", "config.worktree", "modules"} {
			if path := filepath.Join(cfg.gitDir, name); within(folder, path) {
				set[path] = true
			}
		}
		for _, file := range cfg.files {
			if within(folder, file) {
				set[file] = true
			}
		}
		if cfg.hooksDir != "" && within(folder, cfg.hooksDir) {
			set[cfg.hooksDir] = true
		}
	}
	out := make([]string, 0, len(set))
	for path := range set {
		out = append(out, path)
	}
	slices.Sort(out)
	return out, nil
}
