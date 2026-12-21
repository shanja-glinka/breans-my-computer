package personalupdate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
)

const (
	launcherName    = "breans"
	shimName        = "shim.sh"
	shimLimit       = 64 * 1024
	managedLauncher = "\n# BREANS_MANAGED_LAUNCHER=1\n"
	launcherProof   = "launcher-version"
)

// RefreshLauncher installs the selected release's signed launcher after an
// older updater has switched current. It leaves an owner's launcher and a
// release that is no longer current alone.
func RefreshLauncher(ctx context.Context, l Layout, keys personalrelease.KeySet, started string) error {
	st := l.State()
	lock, err := st.LockContext(ctx, "lock")
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release() }()
	cur, err := linkTarget(l.Current())
	if err != nil || cur != started {
		return err
	}
	m, dir, err := verifiedRelease(l, keys, cur)
	if err != nil {
		return err
	}
	return refreshLauncher(l, keys, m, dir, cur)
}

// refreshLauncher runs under the update lock after release admission. It
// copies the same bytes it hashes, leaves custom entries in place, and never
// follows links to a launcher outside the program.
func refreshLauncher(l Layout, keys personalrelease.KeySet, m personalrelease.Manifest, dir, oldVersion string) error {
	change, err := prepareLauncher(l, keys, m, dir, oldVersion)
	if err != nil {
		return err
	}
	return change.publish(l)
}

type launcherChange struct {
	path     string
	data     []byte
	original []byte
	version  string
}

// prepareLauncher verifies the new bytes and pins the signed proof of the old
// bytes before the update can replace its pending release record.
func prepareLauncher(l Layout, keys personalrelease.KeySet, m personalrelease.Manifest, dir, oldVersion string) (launcherChange, error) {
	shim := launcherPayload(m)
	if shim.Name == "" {
		return launcherChange{}, nil
	}
	raw, err := readRegularCapped(filepath.Join(dir, shimName), shimLimit)
	if err != nil {
		return launcherChange{}, err
	}
	if int64(len(raw)) != shim.Size || manifestDigest(raw) != shim.SHA256 {
		return launcherChange{}, fmt.Errorf("%w: %s", ErrDamaged, shimName)
	}
	if !bytes.Contains(raw, []byte(managedLauncher)) {
		return launcherChange{}, nil
	}
	path := filepath.Join(l.Bin(), launcherName)
	if err := l.checkReal(path); err != nil {
		return launcherChange{}, nil // an existing custom layout is left alone
	}
	old, err := readRegularCapped(path, shimLimit)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return launcherChange{}, nil
	}
	if err == nil {
		if bytes.Equal(raw, old) {
			return launcherChange{}, nil
		}
		proof, managed := managedOldLauncher(l, keys, oldVersion, old)
		if !managed {
			return launcherChange{}, nil
		}
		if proof != "" && proof != launcherProofVersion(l.State()) {
			if err := l.State().write(launcherProof, []byte(proof+"\n")); err != nil {
				return launcherChange{}, err
			}
		}
	}
	return launcherChange{path: path, data: raw, original: old, version: versionName(m.Release, m.Serial)}, nil
}

// publish installs the prepared bytes before replacing current. If publication
// fails, the previous release is still selected and its worker can keep running.
func (c launcherChange) publish(l Layout) error {
	if c.path == "" {
		return nil
	}
	gate, free, err := l.State().TryLock("removal.lock")
	if err != nil {
		return err
	}
	if !free {
		return ErrBusy
	}
	defer func() { _ = gate.Release() }()
	if err := l.checkReal(c.path); err != nil {
		return nil // the owner changed the layout after preparation
	}
	if err := os.MkdirAll(l.Bin(), 0o700); err != nil {
		return err
	}
	updated, err := writeAtomicLauncher(c.path, c.data, c.original)
	if err != nil || !updated {
		return err
	}
	return l.State().write(launcherProof, []byte(c.version+"\n"))
}

func launcherPayload(m personalrelease.Manifest) personalrelease.File {
	for _, file := range m.Files {
		if file.Name == shimName {
			return file
		}
	}
	return personalrelease.File{}
}

func managedOldLauncher(l Layout, keys personalrelease.KeySet, oldVersion string, old []byte) (string, bool) {
	digest := manifestDigest(old)
	// Exact bytes of the versioned launchers distributed before this protocol.
	// Older installers could leave these in bin after pruning their versions.
	switch digest {
	case "8500b5dd4019272d5dcc67c025397691215c19affc1cae8a1f0489a99d9435bb", // 04633a188
		"d5290debb89e96bb1a26e6643ccc6ea27c1855560dd8fccae4dc1cda43a36484", // 94e9212f3
		"bba318b2d4a3f6bd97a29fdb74439822a19d322bccf7633bf4d22a5cc2abafca", // dbdde49ae
		"15e2ac393fb72da8339d742e058bfa139a313bb16be50467829cee2baf969264", // 8edbfef43
		"8f793689bb9cfab2c4ca49bec67b0ad6f803f9c9ba023b2f232667d05e071c3f": // cdb6cb067
		return "", true
	}
	lastGood, _ := linkTarget(l.LastGood())
	var pendingVersion string
	if pending, _ := l.State().Pending(); pending != nil {
		pendingVersion = versionName(pending.Label, pending.Serial)
	}
	for _, version := range []string{oldVersion, lastGood, pendingVersion, launcherProofVersion(l.State())} {
		if version == "" {
			continue
		}
		m, _, err := verifiedRelease(l, keys, version)
		if err == nil && launcherPayload(m).SHA256 == digest {
			return version, true
		}
	}
	return "", false
}

func launcherProofVersion(st State) string {
	raw, err := readRegularCapped(filepath.Join(st.Dir, launcherProof), 34)
	if err != nil {
		return ""
	}
	version := strings.TrimSpace(string(raw))
	if _, _, ok := parseVersionName(version); !ok {
		return ""
	}
	return version
}

func writeAtomicLauncher(path string, data, original []byte) (bool, error) {
	dir := filepath.Dir(path)
	f, err := createExclusive(dir, ".breans.tmp-", 0o700)
	if err != nil {
		return false, err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	defer func() { _ = f.Close() }()
	if _, err := f.Write(data); err != nil {
		return false, err
	}
	if err := f.Sync(); err != nil {
		return false, err
	}
	if err := f.Close(); err != nil {
		return false, err
	}
	current, err := readRegularCapped(path, shimLimit)
	if original == nil {
		if !errors.Is(err, os.ErrNotExist) {
			return false, nil // someone created a launcher after inspection
		}
		if err := os.Link(f.Name(), path); err != nil {
			return false, err
		}
	} else {
		if err != nil || !bytes.Equal(current, original) {
			return false, nil // the owner changed the entry after it was inspected
		}
		if err := os.Rename(f.Name(), path); err != nil {
			return false, err
		}
	}
	return true, syncDir(dir)
}
