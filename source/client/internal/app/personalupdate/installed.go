package personalupdate

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
)

// ErrDamaged reports a program of an installed version that does not match the signed release of that version: another
// size or digest, a link or something else than a regular file, or a mode that lets another user change it. Nothing runs
// it, and nothing replaces it in place, because the version may be running: the version is installed anew instead
// (README, «Локальное ядро Work»).
var ErrDamaged = errors.New("personal update: a program of the installed version does not match its release")

// VerifyProgram checks the program plain (such as workcore) of the installed version directory named version for this
// platform and returns its absolute path. Before anything runs it (IMPL-067 B5c): the version is complete; its stored
// release.json and release.json.sig verify with the keys this program trusts now (the built-in keys and the stored
// transitions); the manifest names this very version (label and serial); and the file is a regular file, not a link,
// executable by its owner and writable by nobody else, of the size and sha256 that the manifest names for the platform.
// A refusal is ErrTrust (the manifest), ErrLink (a link on the way), ErrNotComplete or ErrDamaged (the file).
func VerifyProgram(l Layout, builtin personalrelease.KeySet, version, plain string) (string, error) {
	return verifyProgramFor(l, builtin, version, plain, runtime.GOOS, runtime.GOARCH)
}

// verifyProgramFor is VerifyProgram for an explicit platform; tests use it to check the platform they build.
func verifyProgramFor(l Layout, builtin personalrelease.KeySet, version, plain, goos, goarch string) (string, error) {
	m, dir, err := verifiedRelease(l, builtin, version)
	if err != nil {
		return "", err
	}
	f := platformFile(m, plain, goos, goarch)
	if f == nil {
		return "", fmt.Errorf("%w: the release %s has no %s for %s/%s", ErrDamaged, version, plain, goos, goarch)
	}
	path := filepath.Join(dir, plain)
	if err := checkInstalled(l, path, *f); err != nil {
		return "", err
	}
	return path, nil
}

// checkInstalled refuses an installed program that is not the file the manifest names: a link (ErrLink), anything but a
// regular file, a mode that lets group or others write it or the owner not run it, or another size or digest (ErrDamaged).
func checkInstalled(l Layout, path string, f planned) error {
	if err := l.checkReal(path); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrDamaged, filepath.Base(path), err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s is not a regular file", ErrDamaged, filepath.Base(path))
	}
	if perm := info.Mode().Perm(); perm&0o022 != 0 || (f.plain == "WORKCORE.md" && perm&0o400 == 0) || (f.plain != "WORKCORE.md" && perm&0o100 == 0) {
		return fmt.Errorf("%w: %s has mode %o", ErrDamaged, filepath.Base(path), perm)
	}
	ok, err := fileMatches(path, f.size, f.sha)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrDamaged, filepath.Base(path), err)
	}
	if !ok {
		return fmt.Errorf("%w: %s differs from %s in the release", ErrDamaged, filepath.Base(path), f.name)
	}
	return nil
}

// readRegularCapped reads a regular file of at most limit bytes without following a link in its last component. The open
// does not block (O_NONBLOCK), so a FIFO or a device in the place of the file is refused by the type of the opened
// descriptor instead of holding the check (Sol r2 F4).
func readRegularCapped(path string, limit int) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // a file of a version directory, named by the layout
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
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, fmt.Errorf("personal update: %s is larger than %d bytes", path, limit)
	}
	return data, nil
}

// verifiedRelease checks the installed release signature, trust chain and directory identity before a payload is read.
func verifiedRelease(l Layout, builtin personalrelease.KeySet, version string) (personalrelease.Manifest, string, error) {
	m, dir, _, err := verifiedReleaseBytes(l, builtin, version)
	return m, dir, err
}

func verifiedReleaseBytes(l Layout, builtin personalrelease.KeySet, version string) (m personalrelease.Manifest, dir string, raw []byte, err error) {
	label, serial, ok := parseVersionName(version)
	if !ok {
		return personalrelease.Manifest{}, "", nil, fmt.Errorf("personal update: %q is not a version directory name", version)
	}
	dir = l.Version(label, serial)
	if err := l.checkReal(dir); err != nil {
		return personalrelease.Manifest{}, "", nil, err
	}
	if !regularFile(filepath.Join(dir, completeName)) {
		return personalrelease.Manifest{}, "", nil, fmt.Errorf("%w: %s", ErrNotComplete, version)
	}
	raw, err = readRegularCapped(filepath.Join(dir, "release.json"), personalrelease.MaxManifestBytes)
	if err != nil {
		return personalrelease.Manifest{}, "", nil, fmt.Errorf("%w: read the release of %s: %w", ErrTrust, version, err)
	}
	sig, err := readRegularCapped(filepath.Join(dir, "release.json.sig"), personalrelease.MaxSignatureBytes+64)
	if err != nil {
		return personalrelease.Manifest{}, "", nil, fmt.Errorf("%w: read the signature of %s: %w", ErrTrust, version, err)
	}
	stored, err := l.State().StoredChain()
	if err != nil {
		return personalrelease.Manifest{}, "", nil, err
	}
	trusted, _, err := Trusted(builtin, stored)
	if err != nil {
		return personalrelease.Manifest{}, "", nil, err
	}
	if len(trusted) == 0 {
		return personalrelease.Manifest{}, "", nil, fmt.Errorf("%w: %w", ErrTrust, personalrelease.ErrNoKeys)
	}
	m, _, err = personalrelease.Verify(raw, sig, trusted)
	if err != nil {
		return personalrelease.Manifest{}, "", nil, fmt.Errorf("%w: the release of %s: %w", ErrTrust, version, err)
	}
	if m.Release != label || m.Serial != serial {
		return personalrelease.Manifest{}, "", nil, fmt.Errorf("%w: the release stored in %s names %s", ErrTrust, version, versionName(m.Release, m.Serial))
	}
	return m, dir, raw, nil
}
