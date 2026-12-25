package personalupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
)

// Activate makes a complete release the current one, in this order (N4): the switch is recorded as pending, then
// max-serial is raised to the serial, the verified launcher is published, then current is replaced. A crash between two steps leaves a state that the
// shim finishes or undoes on the next start, and calling Activate again finishes it too. A serial below max-serial
// is personalrelease.ErrStale. A release that is already current is left alone, so that a repeated call does not
// reset the count of starts that the shim keeps for a pending release.
func Activate(l Layout, label string, serial uint64, hook Hook) error {
	return activate(l, l.activationKeys, label, serial, "", hook)
}

// Only the installer or updater, with the worker stopped and the release verified,
// can switch to a marked transition release. The deferred switch has neither proof.
func activate(l Layout, builtin personalrelease.KeySet, label string, serial uint64, expectedDigest string, hook Hook) error {
	version := versionName(label, serial)
	m, dir, raw, err := verifiedReleaseBytes(l, builtin, version)
	if err != nil {
		return err
	}
	cur, err := linkTarget(l.Current())
	if err != nil {
		return err
	}
	st := l.State()
	if cur == version {
		if expectedDigest != "" {
			if err := matchActivationManifest(raw, expectedDigest, version); err != nil {
				return err
			}
		}
		if err := refreshLauncher(l, builtin, m, dir, cur); err != nil {
			return err
		}
		if expectedDigest != "" {
			return st.ClearRequest()
		}
		return nil
	}
	deferred := expectedDigest == ""
	if deferred {
		requestLabel, requestSerial, digest, ok, err := st.readRequest()
		if err != nil {
			return err
		}
		if !ok || requestLabel != label || requestSerial != serial || digest == "" {
			return fmt.Errorf("%w: the deferred request has no verified manifest for %s", ErrTrust, version)
		}
		expectedDigest = digest
	}
	if err := matchActivationManifest(raw, expectedDigest, version); err != nil {
		return err
	}
	maxSerial, err := st.MaxSerial()
	if err != nil {
		return err
	}
	if serial < maxSerial {
		return fmt.Errorf("%w: serial %d, installed %d", personalrelease.ErrStale, serial, maxSerial)
	}
	launcher, err := prepareLauncher(l, builtin, m, dir, cur)
	if err != nil {
		return err
	}
	if !deferred {
		if err := st.ClearRequest(); err != nil {
			return err
		}
	}
	if err := st.SetPending(Pending{Label: label, Serial: serial}); err != nil {
		return err
	}
	if err := call(hook, "activate.pending"); err != nil {
		return err
	}
	if err := st.SetMaxSerial(serial); err != nil {
		return err
	}
	if err := call(hook, "activate.max"); err != nil {
		return err
	}
	if err := launcher.publish(l); err != nil {
		return err
	}
	if err := call(hook, "activate.launcher"); err != nil {
		return err
	}
	if err := switchLink(l.Current(), dir); err != nil {
		return err
	}
	return call(hook, "activate.switch")
}

func manifestDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func matchActivationManifest(raw []byte, expectedDigest, version string) error {
	if manifestDigest(raw) != expectedDigest {
		return fmt.Errorf("%w: the signed manifest in %s differs from the selected release", ErrTrust, version)
	}
	return nil
}

// References lists the names of the version directories that a live work session still runs. known is false when the
// list cannot be read; then nothing is removed. A nil References keeps every version.
type References func(ctx context.Context) (dirs []string, known bool, err error)

// Confirmer records that the current release started and worked. It points last-good at the current release, clears
// the pending record, and removes the versions that nothing needs any more. It is called after the worker is ready.
type Confirmer struct {
	// Layout is the directory layout of the program.
	Layout Layout
	// Hook is called at the boundaries of the confirmation; nil in production.
	Hook Hook
	// Refs lists the versions that live work sessions run; nil keeps every version.
	Refs References
	// InUse returns the texts that name a file of the program in use: the command lines of the processes of this computer and the
	// configured commands. Nil keeps every copy of a CLI.
	InUse func(ctx context.Context) ([]string, error)
	// Now returns the current time; nil uses the system clock.
	Now func() time.Time
	// Started is the version directory name (<label>-<serial>) that the confirming process runs from. The confirmation applies
	// only while current names it: a process started from another release never confirms the current one (IMPL-059 B15c).
	Started string
}

// Execute confirms the current release. When no release is pending, or the pending release is not the current one,
// nothing is switched. It waits for an update check that holds the state lock: a confirmation that failed on the lock
// would count as a start that did not confirm, and the shim would roll back a good release. The wait ends with ctx, and
// nothing is written once ctx has ended. A process that does not run the current release confirms nothing.
func (c Confirmer) Execute(ctx context.Context) error {
	if c.Started == "" {
		return errors.New("confirm: the running version is unknown")
	}
	st := c.Layout.State()
	lock, err := st.LockContext(ctx, "lock")
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release() }()
	if err := ctx.Err(); err != nil {
		return err
	}
	cur, err := linkTarget(c.Layout.Current())
	if err != nil {
		return err
	}
	if cur != c.Started {
		return nil
	}
	p, err := st.Pending()
	if err != nil {
		return err
	}
	if p != nil && cur == versionName(p.Label, p.Serial) {
		if err := switchLink(c.Layout.LastGood(), c.Layout.Version(p.Label, p.Serial)); err != nil {
			return err
		}
		if err := call(c.Hook, "confirm.lastgood"); err != nil {
			return err
		}
		if err := st.ClearPending(); err != nil {
			return err
		}
		if err := call(c.Hook, "confirm.pending"); err != nil {
			return err
		}
	}
	label, serial, ok := parseVersionName(cur)
	if ok {
		if err := st.SetStatus(StateCurrent, "", label, serial, clock(c.Now)); err != nil {
			return err
		}
	}
	if err := cleanup(ctx, c.Layout, c.Refs); err != nil {
		return err
	}
	cleanupCLI(ctx, c.Layout, c.Refs, c.InUse)
	return nil
}

// cleanup removes versions that no launcher, switch, retry or live session needs.
// Without a known list of live sessions nothing is removed.
func cleanup(ctx context.Context, l Layout, refs References) error {
	if refs == nil {
		return nil
	}
	live, known, err := refs(ctx)
	if err != nil || !known {
		return nil
	}
	// Nothing is removed through a link: a linked versions directory would reach outside the program's directory.
	if err := l.checkReal(l.Versions()); err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, link := range []string{l.Current(), l.LastGood()} {
		name, err := linkTarget(link)
		if err != nil {
			return err
		}
		keep[name] = true
	}
	st := l.State()
	if proof := launcherProofVersion(st); proof != "" {
		keep[proof] = true
	}
	if p, err := st.Pending(); err == nil && p != nil {
		keep[versionName(p.Label, p.Serial)] = true
	}
	if r, err := st.Retry(); err == nil && r != nil {
		keep[versionName(r.Label, r.Serial)] = true
	}
	// A staged release that waits for a safe moment is kept until Activate switches to it.
	label, serial, requested, err := st.Request()
	if err != nil {
		return nil
	}
	if requested {
		keep[versionName(label, serial)] = true
	}
	for _, d := range live {
		keep[filepath.Base(d)] = true
	}
	entries, err := os.ReadDir(l.Versions())
	if err != nil {
		return nil
	}
	for _, e := range entries {
		name := e.Name()
		base := strings.TrimSuffix(name, ".partial")
		if _, _, ok := parseVersionName(base); !ok || keep[base] || keep[name] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(l.Versions(), name)); err != nil {
			return fmt.Errorf("remove %s: %w", name, err)
		}
	}
	return syncDir(l.Versions())
}

// clock returns the time from now, or the system clock when now is nil.
func clock(now func() time.Time) time.Time {
	if now != nil {
		return now()
	}
	return time.Now()
}
