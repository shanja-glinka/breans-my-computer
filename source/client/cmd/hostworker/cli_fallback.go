package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

// cliFallbacks lets the CLI of the owner's computer run the turns until the program's own checked copy is installed (D-181).
//
// The own copy has one planned path before and after its install (D-173 item 7), and every consumer takes that path at start. For
// as long as no file is there, the path stands for the CLI the owner installed, found by the name it had before the copy was
// planned, provided its version is inside the supported range of the executor (D-172). The moment the copy exists the path is
// itself again, so the next turn runs the copy; a turn that already started keeps the executable it was started with. The owner's
// CLI is only run, never changed, updated or removed, and the sign-in stays the owner's.
//
// What is checked is what is run: the name is resolved to the real file once, the version is tied to the SHA-256 of that file's
// content (not to its path, size or time), and every turn and every session that starts takes that real path and the digest it was
// checked at; a file that changed since is checked again, and a version outside the range is refused.
type cliFallbacks struct {
	// look finds the owner's CLI by its name; the process's PATH in production.
	look func(name string) (string, error)
	// read asks a CLI for its version; the CLI itself in production.
	read  func(ctx context.Context, executor, path string) (string, error)
	byOwn map[string]*cliFallback
}

// cliFallback is the stand-in of one executor.
type cliFallback struct {
	executor string
	// user is the name the executable had before the copy was planned: "codex" or "claude", or HOST_*_BIN.
	user string
	// own is the planned path of the checked copy.
	own string

	mu sync.Mutex
	// digest, ver and err are the version read from the file of that content (one slot: the owner's CLI, or the copy).
	digest string
	ver    string
	err    error
	have   bool
	// quick is the last answer of Using, valid while the file has the same path, size and time: it only words a status, a run
	// never relies on it.
	quick cliQuick
}

// cliQuick remembers what Using said of one file.
type cliQuick struct {
	path    string
	size    int64
	time    time.Time
	version string
	valid   bool
}

// newCLIFallbacks returns the production stand-ins: the PATH lookup and the CLI's own `--version`.
func newCLIFallbacks() *cliFallbacks {
	return &cliFallbacks{look: exec.LookPath, read: readCLIVersion, byOwn: map[string]*cliFallback{}}
}

// arm declares that the path of the checked copy of executor may stand for the CLI the owner runs under user, until the copy exists.
func (c *cliFallbacks) arm(executor, user, own string) {
	if c == nil || user == "" || own == "" {
		return
	}
	c.byOwn[own] = &cliFallback{executor: executor, user: user, own: own}
}

// armed reports whether any executor has a stand-in.
func (c *cliFallbacks) armed() bool { return c != nil && len(c.byOwn) > 0 }

// pinnedCLI is the owner's CLI as it was checked: the real file (no link left), the digest of its content, its version. invoked is the
// path it was found by, under the name the owner calls it (claude-work-2): a session starts by that name, so a wrapper that chooses its
// login by its name still does, and the start checks again that the name still leads to the checked file (IMPL-087 sessions v1, F3).
type pinnedCLI struct {
	path, digest, version string
	invoked               string
}

// choose returns the executable to run in place of bin. The result is empty with no error when bin is no planned path, the copy is
// installed, or the owner has no such CLI: the caller goes on with bin as it is (the earlier behaviour). It is an error when the
// owner's CLI is there but its version is outside the supported range or unreadable: nothing is run then.
func (c *cliFallbacks) choose(bin string) (pinnedCLI, error) {
	if c == nil {
		return pinnedCLI{}, nil
	}
	f := c.byOwn[bin]
	if f == nil {
		return pinnedCLI{}, nil
	}
	if _, err := os.Lstat(f.own); err == nil {
		return pinnedCLI{}, nil
	}
	found, err := c.look(f.user)
	if err != nil {
		return pinnedCLI{}, nil //nolint:nilerr // no CLI of the owner: the planned path is run, and fails as before
	}
	// A link is followed once, here: the file that is checked is the file that is run.
	actual, err := filepath.EvalSymlinks(found)
	if err != nil {
		return pinnedCLI{}, fmt.Errorf("the %s of this computer: %w", f.executor, err)
	}
	digest, err := fileDigest(actual)
	if err != nil {
		return pinnedCLI{}, fmt.Errorf("the %s of this computer: %w", f.executor, err)
	}
	version, err := f.versionOf(c, actual, digest)
	if err != nil {
		return pinnedCLI{}, fmt.Errorf("the %s of this computer: %w", f.executor, err)
	}
	if !clisupport.IsRunnable(f.executor, version) {
		return pinnedCLI{}, errors.New(clisupport.Block(f.executor, version, true))
	}
	return pinnedCLI{path: actual, digest: digest, version: version, invoked: found}, nil
}

// pick is choose for a caller that starts a session: when the own copy is installed it names the copy's digest and version too (the
// path stays empty, the caller keeps its own), so the version always comes from the same choice as the executable.
func (c *cliFallbacks) pick(bin string) (pinnedCLI, error) {
	pinned, err := c.choose(bin)
	if err != nil || pinned.path != "" {
		return pinned, err
	}
	f := c.byOwn[bin]
	if f == nil {
		return pinned, nil
	}
	actual, err := filepath.EvalSymlinks(f.own)
	if err != nil {
		return pinnedCLI{}, nil //nolint:nilerr // no copy and no CLI of the owner: the caller goes on as before
	}
	digest, err := fileDigest(actual)
	if err != nil {
		return pinnedCLI{}, fmt.Errorf("the %s copy of the program: %w", f.executor, err)
	}
	version, err := f.versionOf(c, actual, digest)
	if err != nil {
		return pinnedCLI{}, fmt.Errorf("the %s copy of the program: %w", f.executor, err)
	}
	return pinnedCLI{digest: digest, version: version}, nil
}

// reverify checks, at the moment a session starts, that the file chosen earlier is still what was checked: the digest of its content
// is the same, or, when it changed, its version is read again and must be inside the range. It returns the version that starts.
// The executable itself is not held open between this check and the start (it would need to be run by descriptor): a replacement
// in that gap is a risk that remains.
func (c *cliFallbacks) reverify(bin string, chosen pinnedCLI) (string, error) {
	if c == nil || c.byOwn[bin] == nil || chosen.path == "" {
		return chosen.version, nil
	}
	f := c.byOwn[bin]
	if chosen.invoked != "" {
		// The session starts by its name: the name must still lead to the file that was checked.
		if actual, err := filepath.EvalSymlinks(chosen.invoked); err != nil || actual != chosen.path {
			return "", fmt.Errorf("the %s of this computer no longer leads to the checked file", f.executor)
		}
	}
	digest, err := fileDigest(chosen.path)
	if err != nil {
		return "", fmt.Errorf("the %s of this computer: %w", f.executor, err)
	}
	if digest == chosen.digest {
		return chosen.version, nil
	}
	version, err := f.versionOf(c, chosen.path, digest)
	if err != nil {
		return "", fmt.Errorf("the %s of this computer: %w", f.executor, err)
	}
	if !clisupport.IsRunnable(f.executor, version) {
		return "", errors.New(clisupport.Block(f.executor, version, true))
	}
	return version, nil
}

// Using is the version of the owner's CLI that runs the turns of executor now in place of its own copy, "" when the copy is used
// or there is nothing to use. It words a status and reads the file by its path, size and time; whatever runs is chosen by choose.
func (c *cliFallbacks) Using(executor string) string {
	if c == nil {
		return ""
	}
	for own, f := range c.byOwn {
		if f.executor == executor {
			if version := f.peek(c, own); version != "" {
				return version
			}
		}
	}
	return ""
}

// VersionNow is the version of the CLI that runs the turns of executor at this moment: the owner's CLI while the copy is not
// installed, the copy once it is; "" when nothing here knows (an executor without a stand-in).
func (c *cliFallbacks) VersionNow(executor string) string {
	if c == nil {
		return ""
	}
	for own, f := range c.byOwn {
		if f.executor != executor {
			continue
		}
		if _, err := os.Lstat(own); err != nil {
			return f.peek(c, own)
		}
		actual, err := filepath.EvalSymlinks(own)
		if err != nil {
			return ""
		}
		digest, err := fileDigest(actual)
		if err != nil {
			return ""
		}
		if version, err := f.versionOf(c, actual, digest); err == nil {
			return version
		}
	}
	return ""
}

// peek is Using for one executor.
func (f *cliFallback) peek(c *cliFallbacks, own string) string {
	if _, err := os.Lstat(f.own); err == nil {
		return ""
	}
	found, err := c.look(f.user)
	if err != nil {
		return ""
	}
	actual, err := filepath.EvalSymlinks(found)
	if err != nil {
		return ""
	}
	info, err := os.Stat(actual)
	if err != nil {
		return ""
	}
	f.mu.Lock()
	q := f.quick
	f.mu.Unlock()
	if q.valid && q.path == actual && q.size == info.Size() && q.time.Equal(info.ModTime()) {
		return q.version
	}
	version := ""
	if pinned, err := c.choose(own); err == nil {
		version = pinned.version
	}
	f.mu.Lock()
	f.quick = cliQuick{path: actual, size: info.Size(), time: info.ModTime(), version: version, valid: true}
	f.mu.Unlock()
	return version
}

// resolve is choose for a caller that only needs the executable: bin itself, with no digest, when nothing stands in for it.
func (c *cliFallbacks) resolve(bin string) (path, digest string, err error) {
	pinned, err := c.choose(bin)
	if err != nil || pinned.path == "" {
		return bin, "", err
	}
	return pinned.path, pinned.digest, nil
}

// versionOf reads the version of the executable at path once per content: it is read again only when the digest changes.
func (f *cliFallback) versionOf(c *cliFallbacks, path, digest string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.have && f.digest == digest {
		return f.ver, f.err
	}
	f.digest, f.have = digest, true
	f.ver, f.err = c.read(context.Background(), f.executor, path)
	return f.ver, f.err
}

// fileDigest is the SHA-256 of the content of the file at path, in the form the runner reports (sha256:<hex>).
func fileDigest(path string) (string, error) {
	file, err := os.Open(path) //nolint:gosec // the owner's CLI, resolved to its real file
	if err != nil {
		return "", err
	}
	defer file.Close() //nolint:errcheck // read-only file
	h := sha256.New()
	if _, err := io.Copy(h, file); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

var (
	codexVersionLine  = regexp.MustCompile(`codex-cli ([0-9A-Za-z][0-9A-Za-z.+-]*)`)
	claudeVersionLine = regexp.MustCompile(`(?:^|\s)([0-9A-Za-z][0-9A-Za-z.+-]*) \(Claude Code\)`)
)

// readCLIVersion runs `<path> --version` with the owner's environment and reads the whole version token, the way the adapters do:
// a prerelease or build suffix stays in it and is refused by the range check.
func readCLIVersion(ctx context.Context, executor, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.Env = ownLoginEnv([]string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8"})
	out := &cappedOutput{limit: 1 << 16}
	cmd.Stdout = out
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s --version: %w", executor, err)
	}
	re := codexVersionLine
	if executor == clisupport.Claude {
		re = claudeVersionLine
	}
	m := re.FindSubmatch(out.b)
	if m == nil {
		return "", errors.New("the version is not in the answer of --version")
	}
	return string(m[1]), nil
}

// cappedOutput keeps the start of what a process writes and drops the rest.
type cappedOutput struct {
	b     []byte
	limit int
}

// Write implements io.Writer; it never fails, so the process is not stopped by a long answer.
func (o *cappedOutput) Write(p []byte) (int, error) {
	if room := o.limit - len(o.b); room > 0 {
		o.b = append(o.b, p[:min(len(p), room)]...)
	}
	return len(p), nil
}
