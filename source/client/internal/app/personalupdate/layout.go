// Package personalupdate installs and updates the «Мой компьютер» host program on the owner's machine (IMPL-059
// B15b). It owns the directory layout under one home directory, the signed feed client, the release staging, the
// switch of the current version, the confirmation of a started release, the cleanup of old versions and the checked
// private CLI copies (D-152), and explicitly requested native desktop tools (D-155). The package depends on the release and CLI registry domains and the standard library only.
// It never reads the
// environment: the caller passes the home directory, the built-in trusted keys and the optional hooks.
//
// # Layout
//
// The home directory holds bin/breans (the shim, which is not versioned), versions/<label>-<serial>/ (one
// complete release each), current and last-good (relative symlinks to a version directory), state/ (the updater's
// files, see State) and computer/ (the worker's identity; this package never touches it).
// Provider copies are under cli/<executor>/<version>/ with their SHA-256 receipts; previous copies are retained.
// The CLI list is the optional cli.json of a version, mapped from the content-addressed cli-<hash> payload.
// The separate tools-<hash> payload becomes tools.json; desktop installs only on demand under tools/<tool>/<version>/.
// The data of the local Work core is not under the home directory: it stays in the standard folder of the work core, which every worker denies. A version directory holds hostworker, hostpair, breans.sh and shim.sh under their plain
// names, workcore when the release has it (IMPL-067 B5c), release.json and release.json.sig, and the marker complete,
// which is written last. Partial downloads live in <version>.partial.
//
// # Ordering
//
// A switch to a candidate is pending (state/pending) → max-serial raised → current replaced, with a fsync between
// the steps. A crash between any two steps is finished or undone by the shim (shim.sh) on the next start; the
// updater's own steps are idempotent, so the same candidate can be activated again. Applying a verified manifest
// never changes bytes outside versions/<label>-<serial>(.partial) before the signature is checked. The first release
// of a computer is a baseline instead: max-serial, last-good and current are written with no pending record.
//
// # Links
//
// No step follows a symbolic link under the home directory: each path is checked with Lstat from the home directory
// down (checkReal), temporary files get random names and are created exclusively without following links, and a
// marker or a stored manifest is read without following a link in its last component.
package personalupdate

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
)

// Errors of the update path. Callers match them with errors.Is; the wrapped text carries the detail.
var (
	// ErrTrust reports a feed whose manifest or key chain does not verify. Nothing has been changed when it is returned.
	ErrTrust = errors.New("personal update: the release is not trusted")
	// ErrPayload reports a payload file that is missing, of the wrong size or of the wrong hash. The same candidate is
	// retried later, and a corrected file is accepted without a new manifest.
	ErrPayload = errors.New("personal update: a payload file failed")
	// ErrTransient reports a feed that could not be read (network, status code). It changes no state.
	ErrTransient = errors.New("personal update: the feed is unavailable")
	// ErrBusy reports that another updater holds the state lock.
	ErrBusy = errors.New("personal update: another update is running")
	// ErrNoOrigin reports that state/origin is missing, so the feed cannot be read.
	ErrNoOrigin = errors.New("personal update: the feed address is not set")
	// ErrNotComplete reports a version directory without the complete marker; such a directory is never activated.
	ErrNotComplete = errors.New("personal update: the version is not complete")
	// ErrLink reports a symbolic link on the way to a path that the updater writes or reads. Nothing is followed
	// through a link under the home directory.
	ErrLink = errors.New("personal update: a symbolic link is refused in the program's directories")
)

// Hook is called at each boundary of a multi-step change. A non-nil error stops the operation at that boundary, as a
// crash would; tests use it to check the state left behind. Production code passes nil.
type Hook func(point string) error

// call runs the hook when it is set.
func call(h Hook, point string) error {
	if h == nil {
		return nil
	}
	return h(point)
}

// completeName is the marker that a version directory carries once every payload file is in place.
const completeName = "complete"

// versionPattern matches a version directory name: the 12-digit label, a dash and the serial.
var versionPattern = regexp.MustCompile(`^([0-9a-f]{12})-([1-9]\d*)$`)

// Layout is the directory layout of the program under one home directory.
type Layout struct {
	// Home is the absolute home directory of the program; the shim sets it as BREANS_HOME.
	Home           string
	activationKeys personalrelease.KeySet
}

// WithActivationKeys supplies the running program's trusted keys to deferred activation.
func (l Layout) WithActivationKeys(keys personalrelease.KeySet) Layout {
	l.activationKeys = keys
	return l
}

// Bin returns the directory of the shim.
func (l Layout) Bin() string { return filepath.Join(l.Home, "bin") }

// Versions returns the directory that holds one directory per release.
func (l Layout) Versions() string { return filepath.Join(l.Home, "versions") }

// Current returns the symlink to the version that runs.
func (l Layout) Current() string { return filepath.Join(l.Home, "current") }

// LastGood returns the symlink to the last version that a worker confirmed.
func (l Layout) LastGood() string { return filepath.Join(l.Home, "last-good") }

// State returns the updater's state directory.
func (l Layout) State() State { return State{Dir: filepath.Join(l.Home, "state")} }

// Version returns the directory of one release.
func (l Layout) Version(label string, serial uint64) string {
	return filepath.Join(l.Versions(), versionName(label, serial))
}

// Prepare creates the directories of the layout that the updater writes.
func (l Layout) Prepare() error {
	for _, dir := range []string{l.Home, l.Versions(), l.State().Dir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create %s: %w", dir, err)
		}
	}
	return nil
}

// versionName returns the directory name of one release.
func versionName(label string, serial uint64) string {
	return label + "-" + strconv.FormatUint(serial, 10)
}

// parseVersionName splits a version directory name into its label and serial.
func parseVersionName(name string) (label string, serial uint64, ok bool) {
	m := versionPattern.FindStringSubmatch(name)
	if m == nil {
		return "", 0, false
	}
	serial, err := strconv.ParseUint(m[2], 10, 64)
	if err != nil {
		return "", 0, false
	}
	return m[1], serial, true
}

// linkTarget returns the base name of the version directory that a symlink names, or "" when the link is missing.
func linkTarget(link string) (string, error) {
	target, err := os.Readlink(link)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", fmt.Errorf("read link %s: %w", link, err)
	}
	return filepath.Base(target), nil
}

// switchLink points the symlink at target (an absolute directory) by renaming a new symlink over it. The symlink is
// stored relative to its directory, so the layout can move as a whole. Renaming over a symlink replaces the link
// itself and does not follow it.
func switchLink(link, target string) error {
	rel, err := filepath.Rel(filepath.Dir(link), target)
	if err != nil {
		return fmt.Errorf("relative link: %w", err)
	}
	tmp := link + ".tmp"
	_ = os.Remove(tmp)
	if err := os.Symlink(rel, tmp); err != nil {
		return fmt.Errorf("create link: %w", err)
	}
	if err := os.Rename(tmp, link); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("switch %s: %w", filepath.Base(link), err)
	}
	return syncDir(filepath.Dir(link))
}

// fileExists reports whether path is a regular file or directory that exists. It follows links, so it is not used for
// the markers and the payload of a version directory; regularFile is.
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// regularFile reports whether path is a regular file itself. A link to one is not: the check does not follow it.
func regularFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

// checkReal refuses a symbolic link on the way from the home directory to path, and path itself. A component that does
// not exist yet is fine: the caller creates it as a directory, and the check is repeated after the creation. The home
// directory is not checked, because the caller chose it. A path outside the home directory is an error.
func (l Layout) checkReal(path string) error {
	rel, err := filepath.Rel(l.Home, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("personal update: %s is outside the program's directory", path)
	}
	cur := l.Home
	for part := range strings.SplitSeq(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("personal update: check %s: %w", cur, err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", ErrLink, cur)
		}
		if cur != path && !info.IsDir() {
			return fmt.Errorf("personal update: %s is not a directory", cur)
		}
	}
	return nil
}

// readRegular reads a regular file without following a link in its last component. Callers check the directories on
// the way with checkReal first.
func readRegular(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0) //nolint:gosec // a file of the program's directories, named by the layout
	if errors.Is(err, syscall.ELOOP) {
		return nil, fmt.Errorf("%w: %s", ErrLink, path)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("personal update: %s is not a regular file", path)
	}
	return io.ReadAll(f)
}

// createExclusive creates a new file in dir whose name starts with prefix and ends with random hex digits. It fails
// when anything already has the name, and it never follows a link (O_EXCL and O_NOFOLLOW), so a link planted under a
// guessed name cannot receive the bytes.
func createExclusive(dir, prefix string, perm os.FileMode) (*os.File, error) {
	for range 16 {
		var b [12]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, fmt.Errorf("random name: %w", err)
		}
		f, err := os.OpenFile(filepath.Join(dir, prefix+hex.EncodeToString(b[:])), os.O_CREATE|os.O_EXCL|os.O_RDWR|syscall.O_NOFOLLOW, perm) //nolint:gosec // a new file of a directory checked by checkReal; the name is random
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	return nil, fmt.Errorf("personal update: no free temporary name in %s", filepath.Base(dir))
}

// syncDir fsyncs a directory so that renames and new files in it survive a crash.
func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // the state and version directories of this layout, never a network name
	if err != nil {
		return fmt.Errorf("open %s: %w", dir, err)
	}
	defer func() { _ = d.Close() }()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", dir, err)
	}
	return nil
}

// writeFileAtomic writes data to path through a temporary file: the file is fsynced, renamed over path, and the
// directory is fsynced. Readers see the old or the new content, never a part.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := createExclusive(dir, "."+filepath.Base(path)+".tmp-", 0o600)
	if err != nil {
		return fmt.Errorf("create temporary file: %w", err)
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("sync %s: %w", filepath.Base(path), err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("close %s: %w", filepath.Base(path), err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename %s: %w", filepath.Base(path), err)
	}
	return syncDir(dir)
}

// trimLines splits text into its non-empty trimmed lines.
func trimLines(text []byte) []string {
	var out []string
	for line := range strings.SplitSeq(string(text), "\n") {
		if s := strings.TrimSpace(line); s != "" {
			out = append(out, s)
		}
	}
	return out
}
