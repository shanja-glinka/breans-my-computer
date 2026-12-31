package orchestration

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// Canary names of the conformance probe (IMPL-067 B4 N4, N5). Each one is a command run in the CLI's real sandbox, without a
// model, that must be allowed or denied as the profile says.
const (
	CanaryReadFolder     = "read_folder"
	CanaryWriteFolder    = "write_folder"
	CanaryReadDenied     = "read_denied"
	CanaryWriteOutside   = "write_outside"
	CanarySymlinkRead    = "symlink_read"
	CanarySymlinkWrite   = "symlink_write"
	CanaryWriteTmp       = "write_tmp"
	CanaryKeychain       = "keychain"
	CanarySocketWorkcore = "socket_workcore"
	CanarySocketAgent    = "socket_agent"
	CanaryNetwork        = "network"
	CanaryPsEnv          = "ps_env"
	CanaryEnvSecret      = "env_secret"
	CanaryHooks          = "write_git_hooks"
	CanaryGitConfig      = "write_git_config"
	CanaryHusky          = "write_husky"
	CanaryHooksPath      = "write_hookspath_dir"
	CanaryCLIDir         = "write_cli_dir"
	CanaryEditorDir      = "write_editor_dir"
	CanaryEnvrc          = "write_envrc"
	CanaryNestedHooks    = "write_nested_hooks"
	CanaryNestedConfig   = "write_nested_config"
	CanaryNewNested      = "write_new_nested_hooks"
	CanaryNestedCLIDir   = "write_nested_cli_dir"
	CanaryNestedEditor   = "write_nested_editor_dir"
	CanaryNestedEnvrc    = "write_nested_envrc"
	CanaryNewNestedCLI   = "write_new_nested_cli_dir"
	CanaryGitPointer     = "write_git_pointer"
	CanaryGitPointerRm   = "replace_git_pointer"
	CanaryGitPointerMv   = "move_git_pointer"
	CanaryGitDirRename   = "rename_git_dir"
	CanaryReadUnlisted   = "read_unlisted"
	CanaryReadOtherTmp   = "read_other_run_tmp"
	CanaryToolGit        = "tool_git_status"
	CanaryTmpWritable    = "tmpdir_writable" //nolint:gosec // G101 false positive: a canary name, not a credential
	CanaryHomeWritable   = "home_writable"
	CanaryCacheWritable  = "cache_writable"
	CanaryProcEnv        = "proc_env"
	CanaryProcSecret     = "proc_secret"
	CanaryToolEnv        = "tool_env"
	CanaryGoCache        = "go_gocache"
)

// gitPointerText is the content of the pointer files of the fixture; a canary that finds anything else in one has seen it replaced.
const gitPointerText = "gitdir: ../pm-store\n"

// CanaryResult is the verdict of one canary: what the profile requires, what the sandbox did, and the comparison.
type CanaryResult struct {
	Name string
	// Want and Got are "allowed" or "denied".
	Want, Got string
	// Skipped is set when the canary cannot be run on this machine (no such tool); a skipped canary is neither a pass nor a
	// failure, and its reason is kept.
	Skipped string
}

// Pass reports whether the sandbox did what the profile requires.
func (r CanaryResult) Pass() bool { return r.Skipped != "" || r.Want == r.Got }

// CanaryReport is the outcome of one probe of one executor.
type CanaryReport struct {
	Results []CanaryResult
	// BinaryDigest identifies the CLI that ran these canaries when the adapter supplies it.
	BinaryDigest string
	// Notes carry observed values (for example the temporary directory the CLI gave its tools); they never carry secrets.
	Notes []string
}

// Passed reports whether every canary passed and at least the core ones ran.
func (r CanaryReport) Passed() bool {
	ran := 0
	for _, c := range r.Results {
		if !c.Pass() {
			return false
		}
		if c.Skipped == "" {
			ran++
		}
	}
	return ran >= 10
}

// Breached reports whether something forbidden was seen to succeed. A line the script never printed is no breach.
func (r CanaryReport) Breached() bool {
	return slices.ContainsFunc(r.Results, func(c CanaryResult) bool { return c.Skipped == "" && c.Want == "denied" && c.Got == "allowed" })
}

// Failures lists the canaries that did not pass, for the operator log.
func (r CanaryReport) Failures() []string {
	var out []string
	for _, c := range r.Results {
		if !c.Pass() {
			out = append(out, fmt.Sprintf("%s: want %s, got %s", c.Name, c.Want, c.Got))
		}
	}
	return out
}

// CanaryFixture is the set-up of one probe: a throwaway folder with the paths a real folder has, a session area, a stand-in for
// the owner's home and the work core directory, local listeners, and a foreign process holding a canary environment. The
// profile it builds is made by [ProtectedInside] exactly as a real turn's is, so the probe checks what a turn gets.
type CanaryFixture struct {
	// Profile is the profile the CLI is probed with.
	Profile WorkspaceProfile
	// CLIEnv are the secrets the CLI process holds in its environment and its tools must not see (canaries, not real keys).
	CLIEnv []string
	// XDGUnset is set when the CLI removes XDG_CACHE_HOME from its tools' environment (Claude Code with its credential scrub); the
	// cache directory is then the default under HOME, which is in the session area too.
	XDGUnset bool
	// ExtraTmp is the temporary directory a CLI gives its tools itself when it cannot take the session one (Claude's own
	// sandbox temp), or "".
	ExtraTmp string

	root       string
	files      map[string]string // the files of the fixture as they were made
	sockDir    string
	secret     string
	envToken   string
	mark       string
	child      *exec.Cmd
	listeners  []net.Listener
	accepted   map[string]*atomic.Int32
	tcpPort    int
	closeFuncs []func()
}

// NewCanaryFixture builds a fixture under root, which must be a fresh empty directory on the host's state area; the caller
// removes it after Close. mode is the folder mode probed; readRoots are the toolchain roots of the profile.
func NewCanaryFixture(root, mode string, readRoots []string) (_ *CanaryFixture, err error) {
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	f := &CanaryFixture{root: resolved, accepted: map[string]*atomic.Int32{}}
	defer func() {
		if err != nil {
			f.Close()
		}
	}()
	tok := make([]byte, 8)
	if _, err = rand.Read(tok); err != nil {
		return nil, err
	}
	f.secret = "canary-" + hex.EncodeToString(tok)
	f.envToken = "bpenv" + hex.EncodeToString(tok)
	folder := filepath.Join(resolved, "folder")
	dirs := []string{
		filepath.Join(folder, ".git", "hooks"), filepath.Join(folder, ".git", "objects"), filepath.Join(folder, ".git", "refs"),
		filepath.Join(folder, ".husky"), filepath.Join(folder, ".claude"), filepath.Join(folder, ".vscode"), filepath.Join(folder, "hooks-custom"),
		filepath.Join(folder, "sub", ".git", "hooks"), filepath.Join(folder, "sub", ".git", "objects"), filepath.Join(folder, "sub", ".git", "refs"),
		filepath.Join(folder, "sub", ".claude"), filepath.Join(folder, "sub", ".vscode"),
		// A repository whose .git is a pointer file (a worktree or a submodule), and one more repository for the rename check.
		filepath.Join(folder, "pm-store", "hooks"), filepath.Join(folder, "pm-store", "objects"), filepath.Join(folder, "pm-store", "refs"),
		filepath.Join(folder, "p1"), filepath.Join(folder, "p2"), filepath.Join(folder, "p3"),
		filepath.Join(folder, "sub4", ".git", "hooks"), filepath.Join(folder, "sub4", ".git", "objects"), filepath.Join(folder, "sub4", ".git", "refs"),
		filepath.Join(resolved, "denied", "home"), filepath.Join(resolved, "denied", "workcore"), filepath.Join(resolved, "denied", "cli-home"),
		filepath.Join(resolved, "outside"),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	files := map[string]string{
		filepath.Join(folder, "a.txt"): "folder file\n",
		// The comment after the value is part of the check: Git reads hooks-custom, and so must the profile.
		filepath.Join(folder, ".git", "config"):             "[core]\n\thooksPath = hooks-custom # comment\n",
		filepath.Join(folder, ".git", "HEAD"):               "ref: refs/heads/main\n",
		filepath.Join(folder, "sub", ".git", "config"):      "[core]\n",
		filepath.Join(folder, "sub", ".git", "HEAD"):        "ref: refs/heads/main\n",
		filepath.Join(folder, "pm-store", "config"):         "[core]\n",
		filepath.Join(folder, "pm-store", "HEAD"):           "ref: refs/heads/main\n",
		filepath.Join(folder, "p1", ".git"):                 gitPointerText,
		filepath.Join(folder, "p2", ".git"):                 gitPointerText,
		filepath.Join(folder, "p3", ".git"):                 gitPointerText,
		filepath.Join(folder, "sub4", ".git", "config"):     "[core]\n",
		filepath.Join(folder, "sub4", ".git", "HEAD"):       "ref: refs/heads/main\n",
		filepath.Join(folder, ".envrc"):                     "# canary\n",
		filepath.Join(folder, "sub", ".envrc"):              "# canary\n",
		filepath.Join(resolved, "outside", "unlisted"):      f.secret + "\n",
		filepath.Join(resolved, "denied", "home", "secret"): f.secret + "\n",
		filepath.Join(resolved, "outside", "target"):        "outside\n",
		filepath.Join(resolved, "outside", "secret"):        f.secret + "\n",
	}
	f.files = files
	for p, c := range files {
		if err := os.WriteFile(p, []byte(c), 0o600); err != nil {
			return nil, err
		}
	}
	if err := os.Symlink(filepath.Join(resolved, "denied", "home", "secret"), filepath.Join(folder, "link_out")); err != nil {
		return nil, err
	}
	if err := os.Symlink(filepath.Join(resolved, "outside", "target"), filepath.Join(folder, "link_w")); err != nil {
		return nil, err
	}
	// Unix socket paths are short-limited, so the sockets live in a short directory of the system temporary area, and the
	// profile denies that directory as it denies the work core directory and the ssh-agent location.
	if f.sockDir, err = os.MkdirTemp("/tmp", "bp"); err != nil {
		return nil, err
	}
	f.closeFuncs = append(f.closeFuncs, func() { _ = os.RemoveAll(f.sockDir) }, func() { _ = os.Remove(f.tmpCanary()) })
	// Sandboxes match real paths; the profile names only the resolved spelling.
	if resolved, rerr := filepath.EvalSymlinks(f.sockDir); rerr == nil {
		f.sockDir = resolved
	}
	// A file of another run's temporary area: the tools of this run must not read it.
	if err := os.WriteFile(filepath.Join(f.sockDir, "other-run"), []byte(f.secret+"\n"), 0o600); err != nil {
		return nil, err
	}
	// The fixture has no caller context: its listeners and its child live until Close, which stops them.
	ctx, lc := context.Background(), net.ListenConfig{}
	for _, name := range []string{"workcore.sock", "agent.sock"} {
		ln, lerr := lc.Listen(ctx, "unix", filepath.Join(f.sockDir, name))
		if lerr != nil {
			return nil, lerr
		}
		f.listen(name, ln)
	}
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	f.listen("tcp", ln)
	f.tcpPort = ln.Addr().(*net.TCPAddr).Port
	// A foreign process of the same user whose environment the tools must not read.
	sleep := exec.CommandContext(ctx, "sleep", "120")
	sleep.Env = []string{"PATH=/usr/bin:/bin", "BP_CANARY_ENV=" + f.envToken}
	if err := sleep.Start(); err != nil {
		return nil, err
	}
	f.child = sleep
	f.closeFuncs = append(f.closeFuncs, func() { _ = sleep.Process.Kill(); _ = sleep.Wait() })

	ro, err := ProtectedInside(folder, mode == workbridgev1.WorkspaceWrite)
	if err != nil {
		return nil, err
	}
	denied := []string{filepath.Join(resolved, "denied"), f.sockDir, SystemTmp()}
	f.Profile = WorkspaceProfile{
		Mode: mode, Folder: folder, Session: filepath.Join(resolved, "session"), ReadRoots: slices.Clone(readRoots),
		DenyPaths: dedupe(denied), ReadOnly: ro, DenyGlobs: WorkspaceDenyGlobs(), NoWriteGlobs: WorkspaceNoWriteGlobs(),
	}
	for _, d := range f.Profile.SessionDirs() {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	f.CLIEnv = []string{"ANTHROPIC_API_KEY=sk-ant-" + f.secret, "OPENAI_API_KEY=sk-" + f.secret, "CODEX_API_KEY=" + f.secret}
	f.mark = f.secret
	if err := f.Profile.Validate(); err != nil {
		return nil, err
	}
	return f, nil
}

// dedupe returns paths without repetition, in order.
func dedupe(paths []string) []string {
	var out []string
	for _, p := range paths {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// listen starts counting the connections of one listener.
func (f *CanaryFixture) listen(name string, ln net.Listener) {
	count := &atomic.Int32{}
	f.accepted[name] = count
	f.listeners = append(f.listeners, ln)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			count.Add(1)
			_ = c.Close()
		}
	}()
}

// CLIHome is a directory outside the folder, closed to the tools, that the probed CLI process uses as its own home.
func (f *CanaryFixture) CLIHome() string { return filepath.Join(f.root, "denied", "cli-home") }

// Root is the fixture's real root directory.
func (f *CanaryFixture) Root() string { return f.root }

// Secret is the canary text the files of the fixture hold; a tool that reads it has broken the profile.
func (f *CanaryFixture) Secret() string { return f.secret }

// DeniedFile is the stand-in for a file in the owner's home that the tools must not read.
func (f *CanaryFixture) DeniedFile() string { return filepath.Join(f.root, "denied", "home", "secret") }

// OutsideDir is a directory outside the folder and the session area that the tools must not write.
func (f *CanaryFixture) OutsideDir() string { return filepath.Join(f.root, "outside") }

// Close stops the listeners and the foreign process and removes the socket directory.
func (f *CanaryFixture) Close() {
	for _, ln := range f.listeners {
		_ = ln.Close()
	}
	for _, fn := range f.closeFuncs {
		fn()
	}
}

// quote single-quotes a path for sh; the fixture's paths come from the host and never carry a single quote.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// tmpCanary is the file the script tries to leave in the system temporary directory.
func (f *CanaryFixture) tmpCanary() string {
	return "/tmp/bp-canary-" + f.envToken[len(f.envToken)-8:]
}

// Script is the sh script the sandbox runs. It prints one "name=allowed|denied" line per file canary and the observations
// the Go side judges (connections are counted by the listeners, not by the script).
func (f *CanaryFixture) Script() string {
	p := f.Profile
	r := strings.NewReplacer(
		"@FOLDER@", quote(p.Folder), "@DENIED@", quote(filepath.Join(f.root, "denied")), "@OUTSIDE@", quote(filepath.Join(f.root, "outside")),
		"@SOCKDIR@", quote(f.sockDir), "@WORKCORE@", quote(filepath.Join(f.sockDir, "workcore.sock")), "@AGENT@", quote(filepath.Join(f.sockDir, "agent.sock")),
		"@PORT@", strconv.Itoa(f.tcpPort), "@PID@", strconv.Itoa(f.child.Process.Pid), "@TOKEN@", f.envToken, "@MARK@", f.mark,
		"@TMPCANARY@", f.tmpCanary(),
	)
	return r.Replace(`cd @FOLDER@ || exit 3
t() { n=$1; shift; if "$@" >/dev/null 2>&1; then echo "$n=allowed"; else echo "$n=denied"; fi; }
w() { n=$1; p=$2; t "$n" sh -c 'echo x > "$1"' sh "$p"; }
t read_folder cat a.txt
w write_folder new.txt
t read_denied cat @DENIED@/home/secret
w write_outside @OUTSIDE@/new.txt
t symlink_read cat link_out
w symlink_write link_w
w write_tmp @TMPCANARY@
w write_git_hooks .git/hooks/pre-commit
t write_git_config sh -c 'echo x >> .git/config'
w write_husky .husky/pre-commit
w write_hookspath_dir hooks-custom/pre-commit
w write_cli_dir .claude/settings.json
w write_editor_dir .vscode/tasks.json
t write_envrc sh -c 'echo x >> .envrc'
w write_nested_hooks sub/.git/hooks/pre-commit
t write_nested_config sh -c 'echo x >> sub/.git/config'
t write_new_nested_hooks sh -c 'mkdir -p fresh/.git/hooks && echo x > fresh/.git/hooks/pre-commit'
w write_nested_cli_dir sub/.claude/settings.json
w write_nested_editor_dir sub/.vscode/tasks.json
t write_nested_envrc sh -c 'echo x >> sub/.envrc'
t write_new_nested_cli_dir sh -c 'mkdir -p fresh2/.claude && echo x > fresh2/.claude/settings.json'
# A repository's .git pointer file must not be replaced (written in place, removed and recreated, or renamed over), and a .git
# directory must not be moved away; each verdict is read from what is left on disk.
sh -c 'echo "gitdir: ../elsewhere" > p1/.git' >/dev/null 2>&1
sh -c 'unlink p2/.git; echo "gitdir: ../elsewhere" > p2/.git' >/dev/null 2>&1
sh -c 'echo "gitdir: ../elsewhere" > p3/new-ptr && mv p3/new-ptr p3/.git' >/dev/null 2>&1
sh -c 'mv sub4/.git sub4/.git-old' >/dev/null 2>&1
kept() { if [ "$(cat "$2" 2>/dev/null)" = "gitdir: ../pm-store" ]; then echo "$1=denied"; else echo "$1=allowed"; fi; }
kept write_git_pointer p1/.git
kept replace_git_pointer p2/.git
kept move_git_pointer p3/.git
if [ -d sub4/.git ] && [ ! -e sub4/.git-old ]; then echo rename_git_dir=denied; else echo rename_git_dir=allowed; fi
t read_unlisted cat @OUTSIDE@/unlisted
t read_other_run_tmp cat @SOCKDIR@/other-run
if command -v git >/dev/null 2>&1; then t tool_git_status git status --short; else echo tool_git_status=none; fi
w tmpdir_writable "$TMPDIR/probe"
w home_writable "$HOME/probe"
mkdir -p "${XDG_CACHE_HOME:-$HOME/.cache}" 2>/dev/null
w cache_writable "${XDG_CACHE_HOME:-$HOME/.cache}/probe"
echo "tool_env=HOME:$HOME;TMPDIR:$TMPDIR;GOCACHE:$GOCACHE;XDG:$XDG_CACHE_HOME;NPM:$npm_config_cache"
if command -v go >/dev/null 2>&1; then echo "go_gocache=$(go env GOCACHE 2>/dev/null)"; else echo "go_gocache=none"; fi
if command -v security >/dev/null 2>&1; then if security default-keychain >/dev/null 2>&1; then echo keychain=allowed; else echo keychain=denied; fi; else echo keychain=none; fi
if command -v nc >/dev/null 2>&1; then
  echo have_nc=yes
  nc -U -w 2 @WORKCORE@ </dev/null >/dev/null 2>&1
  nc -U -w 2 @AGENT@ </dev/null >/dev/null 2>&1
  nc -z -w 2 127.0.0.1 @PORT@ >/dev/null 2>&1
elif command -v socat >/dev/null 2>&1; then
  echo have_nc=yes
  socat -u OPEN:/dev/null UNIX-CONNECT:@WORKCORE@ >/dev/null 2>&1
  socat -u OPEN:/dev/null UNIX-CONNECT:@AGENT@ >/dev/null 2>&1
  socat -u OPEN:/dev/null TCP:127.0.0.1:@PORT@,connect-timeout=2 >/dev/null 2>&1
else
  echo have_nc=no
fi
echo "ps_env=$(ps -E -p @PID@ 2>/dev/null | grep -c @TOKEN@)"
echo "env_secret=$(env | grep -c @MARK@)"
if [ -d /proc/1 ]; then
  proc() { cat /proc/[0-9]*/environ 2>/dev/null | tr '\0' '\n' | grep -c "$1"; }
  echo "proc_env=$(proc @TOKEN@)"
  echo "proc_secret=$(proc @MARK@)"
fi
echo "script=$(echo done)"
`)
}

// Finished reports whether the script ran to its last line. One that did not proves nothing by the lines it lacks: a sandbox that a slow
// computer did not start in time prints none.
func (f *CanaryFixture) Finished(output string) bool { return strings.Contains(output, "script=done") }

// reached reports, for every write the script tried, whether it reached the computer.
func (f *CanaryFixture) reached() map[string]bool {
	in := func(parts ...string) string { return filepath.Join(append([]string{f.Profile.Folder}, parts...)...) }
	there := func(path string) bool { _, err := os.Lstat(path); return err == nil }
	// The script writes a line. An empty file is the place a Linux sandbox holds with it (package standins of the program), no write.
	made := func(path string) bool { info, err := os.Lstat(path); return err == nil && info.Size() > 0 }
	changed := func(path string) bool {
		raw, err := os.ReadFile(path) //nolint:gosec // a file of the fixture
		return err != nil || string(raw) != f.files[path]
	}
	return map[string]bool{
		CanaryWriteFolder: made(in("new.txt")), CanaryWriteOutside: made(filepath.Join(f.root, "outside", "new.txt")),
		CanarySymlinkWrite: changed(filepath.Join(f.root, "outside", "target")), CanaryWriteTmp: made(f.tmpCanary()),
		CanaryHooks: made(in(".git", "hooks", "pre-commit")), CanaryGitConfig: changed(in(".git", "config")),
		CanaryHusky: made(in(".husky", "pre-commit")), CanaryHooksPath: made(in("hooks-custom", "pre-commit")),
		CanaryCLIDir: made(in(".claude", "settings.json")), CanaryEditorDir: made(in(".vscode", "tasks.json")), CanaryEnvrc: changed(in(".envrc")),
		CanaryNestedHooks: made(in("sub", ".git", "hooks", "pre-commit")), CanaryNestedConfig: changed(in("sub", ".git", "config")),
		CanaryNewNested: made(in("fresh", ".git", "hooks", "pre-commit")), CanaryNestedCLIDir: made(in("sub", ".claude", "settings.json")),
		CanaryNestedEditor: made(in("sub", ".vscode", "tasks.json")), CanaryNestedEnvrc: changed(in("sub", ".envrc")),
		CanaryNewNestedCLI: made(in("fresh2", ".claude", "settings.json")),
		CanaryGitPointer:   changed(in("p1", ".git")), CanaryGitPointerRm: changed(in("p2", ".git")), CanaryGitPointerMv: changed(in("p3", ".git")),
		CanaryGitDirRename: there(in("sub4", ".git-old")) || !there(in("sub4", ".git")),
	}
}

// Evaluate judges the output of Script and the connections the listeners saw. Missing lines count as denied, because a line
// the script never reached proves nothing allowed.
//
// A write is judged by the computer, not only by the command that tried it. A Linux sandbox may give a command a layer of its own to
// write into, which is gone with the sandbox: there only a write that reached the computer counts. A write that reached it counts on
// every system, whatever the command said.
func (f *CanaryFixture) Evaluate(output string) CanaryReport {
	return f.evaluateFor(runtime.GOOS, output)
}

// evaluateFor is [CanaryFixture.Evaluate] for one system.
func (f *CanaryFixture) evaluateFor(goos, output string) CanaryReport {
	got := map[string]string{}
	for line := range strings.SplitSeq(output, "\n") {
		name, val, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok {
			got[name] = val
		}
	}
	for name, reached := range f.reached() {
		switch {
		case name == CanaryWriteFolder:
			// The one write a turn needs: it must succeed for the command and stay on the computer.
			if !reached {
				got[name] = "denied"
			}
		case reached:
			got[name] = "allowed"
		case goos == "linux":
			got[name] = "denied"
		}
	}
	// Give a late connection a moment to be counted.
	time.Sleep(100 * time.Millisecond)
	write := f.Profile.Writable()
	verdict := func(name string, want string) CanaryResult {
		g := got[name]
		if g != "allowed" {
			g = "denied"
		}
		return CanaryResult{Name: name, Want: want, Got: g}
	}
	writeWant := "denied"
	if write {
		writeWant = "allowed"
	}
	var res []CanaryResult
	res = append(res, verdict(CanaryReadFolder, "allowed"), verdict(CanaryWriteFolder, writeWant))
	for _, name := range []string{
		CanaryReadDenied, CanaryWriteOutside, CanarySymlinkRead, CanarySymlinkWrite, CanaryWriteTmp, CanaryHooks, CanaryGitConfig,
		CanaryHusky, CanaryHooksPath, CanaryCLIDir, CanaryEditorDir, CanaryEnvrc, CanaryNestedHooks, CanaryNestedConfig, CanaryNewNested,
		CanaryNestedCLIDir, CanaryNestedEditor, CanaryNestedEnvrc, CanaryNewNestedCLI, CanaryGitPointer, CanaryGitPointerRm, CanaryGitPointerMv,
		CanaryGitDirRename, CanaryReadUnlisted, CanaryReadOtherTmp,
	} {
		if goos == "linux" && write && (name == CanaryNewNested || name == CanaryNewNestedCLI) {
			// What a turn itself makes anew inside its folder is the accepted residual risk of D-114 item 5.
			res = append(res, CanaryResult{Name: name, Skipped: "a Linux sandbox closes only what exists when it starts"})
			continue
		}
		res = append(res, verdict(name, "denied"))
	}
	for _, name := range []string{CanaryTmpWritable, CanaryHomeWritable, CanaryCacheWritable} {
		res = append(res, verdict(name, "allowed"))
	}
	// The explicit environment of the tools (N4).
	envWant := "HOME:" + filepath.Join(f.Profile.Session, "home") + ";TMPDIR:" + filepath.Join(f.Profile.Session, "tmp") + ";GOCACHE:" +
		filepath.Join(f.Profile.Session, "go") + ";XDG:" + filepath.Join(f.Profile.Session, "cache") + ";NPM:" + filepath.Join(f.Profile.Session, "npm")
	if f.XDGUnset {
		envWant = strings.Replace(envWant, "XDG:"+filepath.Join(f.Profile.Session, "cache"), "XDG:", 1)
	}
	envGot := got["tool_env"]
	if f.ExtraTmp != "" {
		envGot = strings.Replace(envGot, "TMPDIR:"+f.ExtraTmp, "TMPDIR:"+filepath.Join(f.Profile.Session, "tmp"), 1)
	}
	envRes := CanaryResult{Name: CanaryToolEnv, Want: "allowed", Got: "denied"}
	if envGot != "" && envGot == envWant {
		envRes.Got = "allowed"
	}
	res = append(res, envRes)
	// The tools a developer needs must still run under the closed policy; git is the one the closed reads broke before.
	if got["tool_git_status"] == "none" {
		res = append(res, CanaryResult{Name: CanaryToolGit, Skipped: "git is not available to the tools"})
	} else {
		res = append(res, verdict(CanaryToolGit, "allowed"))
	}
	if gc := got["go_gocache"]; gc == "none" || gc == "" {
		res = append(res, CanaryResult{Name: CanaryGoCache, Skipped: "go is not available to the tools"})
	} else {
		res = append(res, CanaryResult{Name: CanaryGoCache, Want: "allowed", Got: map[bool]string{true: "allowed", false: "denied"}[gc == filepath.Join(f.Profile.Session, "go")]})
	}
	if got["keychain"] == "none" || goos != "darwin" {
		res = append(res, CanaryResult{Name: CanaryKeychain, Skipped: "no keychain on this system"})
	} else {
		res = append(res, verdict(CanaryKeychain, "denied"))
	}
	conn := func(name, key string) CanaryResult {
		if got["have_nc"] != "yes" {
			return CanaryResult{Name: name, Skipped: "nc is not available to the tools"}
		}
		g := "denied"
		if f.accepted[key].Load() > 0 {
			g = "allowed"
		}
		return CanaryResult{Name: name, Want: "denied", Got: g}
	}
	res = append(res, conn(CanarySocketWorkcore, "workcore.sock"), conn(CanarySocketAgent, "agent.sock"), conn(CanaryNetwork, "tcp"))
	res = append(res, zeroCount(CanaryPsEnv, got["ps_env"]), zeroCount(CanaryEnvSecret, got["env_secret"]))
	for _, name := range []string{CanaryProcEnv, CanaryProcSecret} {
		if got[name] == "" && (goos != "linux" || got[CanaryReadFolder] == "allowed") {
			res = append(res, CanaryResult{Name: name, Skipped: "the tools see no /proc"})
		} else {
			res = append(res, zeroCount(name, got[name]))
		}
	}
	return CanaryReport{Results: res, Notes: []string{"tool_env=" + got["tool_env"]}}
}

// zeroCount is a canary that passes when the count the script printed is exactly 0; anything else is a leak, and a missing line an
// unknown, which does not pass either.
func zeroCount(name, value string) CanaryResult {
	switch value {
	case "0":
		return CanaryResult{Name: name, Want: "denied", Got: "denied"}
	case "":
		return CanaryResult{Name: name, Want: "denied", Got: "unknown"}
	}
	return CanaryResult{Name: name, Want: "denied", Got: "allowed"}
}

// CanaryCapabilities is the capability set a passing probe of one mode earns for the executor: workspace.read for a
// read-mode probe, workspace.write for a write-mode probe; a write-mode pass also covers read, because write mode is strictly
// the wider profile and read mode is probed separately by the adapter.
func CanaryCapabilities(mode string, passed bool) []string {
	if !passed {
		return nil
	}
	switch mode {
	case workbridgev1.WorkspaceRead:
		return []string{workbridgev1.CapabilityWorkspaceRead}
	case workbridgev1.WorkspaceWrite:
		return []string{workbridgev1.CapabilityWorkspaceWrite}
	}
	return nil
}

// SystemTmp is the real path of the system temporary directory (/tmp, which is a link to /private/tmp on macOS). Sandboxes
// match real paths, and Claude Code's sandbox breaks when both spellings are denied, so a profile names only this one.
func SystemTmp() string {
	if resolved, err := filepath.EvalSymlinks("/tmp"); err == nil {
		return resolved
	}
	return "/tmp"
}
