package personalupdate

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
)

// Installer installs a feed that the installer script downloaded into one directory. It verifies the manifest and the
// key chain with the built-in and the stored keys, stages the release for this platform, and then either activates it
// (no worker is running) or records an update request (a worker is running and switches at a safe moment). A
// re-install of the same serial is allowed; an older serial is refused.
type Installer struct {
	// Layout is the directory layout of the program.
	Layout Layout
	// Builtin holds the trusted keys built into the program; an empty set refuses every feed.
	Builtin personalrelease.KeySet
	// Hook is called at the boundaries of the staging and the switch; nil in production.
	Hook Hook
	// Now returns the current time; nil uses the system clock.
	Now func() time.Time
	// Origin is the feed address this install takes the release from. The serial is kept per origin (D-175): the feed is
	// compared with the highest serial of this origin only, and a successful install records the address in state/origin,
	// so a computer can move between servers while a rollback within one server stays refused. Empty means the address
	// that state/origin already holds, which is how an install from before D-175 behaved.
	Origin string
}

// Execute verifies the feed in dir and installs it. A feed that does not verify is refused with ErrTrust, and nothing
// is written in that case. The returned outcome is OutcomeSwitched or OutcomeRequested.
func (i Installer) Execute(ctx context.Context, dir string) (Outcome, error) {
	now := clock(i.Now)
	if i.Origin != "" {
		if _, err := ParseOrigin(i.Origin); err != nil {
			return Outcome{}, fmt.Errorf("install origin: %w", err)
		}
	}
	if err := i.Layout.Prepare(); err != nil {
		return Outcome{}, err
	}
	st := i.Layout.State()
	lock, ok, err := st.TryLock("lock")
	if err != nil {
		return Outcome{}, err
	}
	if !ok {
		return Outcome{}, ErrBusy
	}
	defer func() { _ = lock.Release() }()

	storedChain, err := st.StoredChain()
	if err != nil {
		return Outcome{}, err
	}
	anchors, kept, err := Trusted(i.Builtin, storedChain)
	if err != nil {
		return Outcome{}, err
	}
	if len(anchors) == 0 {
		return Outcome{}, fmt.Errorf("%w: %w", ErrTrust, personalrelease.ErrNoKeys)
	}
	src := DirSource{Dir: dir}
	trusted, chain, err := Trust(ctx, src, anchors)
	if err != nil {
		return Outcome{}, err
	}
	// The verified transitions are kept before the manifest is read: their progress survives a failed manifest.
	if err := st.SetStoredChain(slices.Concat(kept, chain)); err != nil {
		return Outcome{}, err
	}
	m, raw, sig, err := Manifest(ctx, src, trusted)
	if err != nil {
		return Outcome{}, err
	}
	maxSerial, rejected, err := i.records(st)
	if err != nil {
		return Outcome{}, err
	}
	installed, err := installedSerial(i.Layout)
	if err != nil {
		return Outcome{}, err
	}
	maxSerial = max(maxSerial, installed)
	// The serial of the feed is passed as pending, so that the same serial is admitted again (a re-install).
	if err := personalrelease.Admit(m.Serial, maxSerial, rejected, m.Serial); err != nil {
		return Outcome{}, err
	}
	if _, err := Stage(ctx, i.Layout, src, m, raw, sig, i.Hook); err != nil {
		return Outcome{}, err
	}
	version := versionName(m.Release, m.Serial)
	digest := manifestDigest(raw)
	candidate, _, stored, err := verifiedReleaseBytes(i.Layout, i.Builtin, version)
	if err != nil {
		return Outcome{}, err
	}
	if err := matchActivationManifest(stored, digest, version); err != nil {
		return Outcome{}, err
	}
	cur, err := linkTarget(i.Layout.Current())
	if err != nil {
		return Outcome{}, err
	}
	// The address is recorded only now that the release is admitted and staged: a refused install changes nothing. From
	// here the state's own records (MaxSerial, Rejected, Activate) are those of the new origin.
	if i.Origin != "" {
		if err := st.SetOrigin(i.Origin); err != nil {
			return Outcome{}, err
		}
	}
	if cur == "" {
		return i.baseline(st, now, candidate, raw)
	}
	up := Updater{Layout: i.Layout, Builtin: i.Builtin, Now: i.Now, Hook: i.Hook}
	out, err := up.apply(st, now, candidate, raw, false)
	if err != nil {
		return out, err
	}
	return out, i.repairLastGood(st, m)
}

// records returns the highest serial and the rejected serials of the origin this install takes the release from. The records
// of the state directory from before D-175 are first attributed to the recorded origin, so that they never count for another.
func (i Installer) records(st State) (maxSerial uint64, rejected []uint64, err error) {
	err = st.MigrateSerials()
	if err != nil {
		return 0, nil, err
	}
	if i.Origin == "" {
		if maxSerial, err = st.MaxSerial(); err != nil {
			return 0, nil, err
		}
		rejected, err = st.Rejected()
		return maxSerial, rejected, err
	}
	if maxSerial, err = st.MaxSerialFor(i.Origin); err != nil {
		return 0, nil, err
	}
	rejected, err = st.RejectedFor(i.Origin)
	return maxSerial, rejected, err
}

// baseline makes the first release of this computer current. No worker has run it, so there is nothing to return to
// and no record is pending: max-serial, last-good and current are written in that order, each one durable before the
// next. A pending record would make the shim count starts of a release that no rollback target exists for, so none is
// written. A crash between two steps leaves a state that the next install completes: it finds no current release (or
// the current one with no last-good, see repairLastGood) and takes the same steps again.
func (i Installer) baseline(st State, now time.Time, m personalrelease.Manifest, raw []byte) (Outcome, error) {
	wl, free, err := st.TryLock("worker.lock")
	if err != nil {
		return Outcome{}, err
	}
	if free {
		defer func() { _ = wl.Release() }()
	}
	version := versionName(m.Release, m.Serial)
	digest := manifestDigest(raw)
	_, dir, stored, err := verifiedReleaseBytes(i.Layout, i.Builtin, version)
	if err != nil {
		return Outcome{}, err
	}
	if err := matchActivationManifest(stored, digest, version); err != nil {
		return Outcome{}, err
	}
	if !free {
		if err := st.SetVerifiedRequest(m.Release, m.Serial, raw, false); err != nil {
			return Outcome{}, err
		}
		return Outcome{Kind: OutcomeRequested, Label: m.Release, Serial: m.Serial}, st.SetStatus(StateDeferred, "running", m.Release, m.Serial, now)
	}
	launcher, err := prepareLauncher(i.Layout, i.Builtin, m, dir, "")
	if err != nil {
		return Outcome{}, err
	}
	if err := st.ClearRequest(); err != nil {
		return Outcome{}, err
	}
	if err := st.SetMaxSerial(m.Serial); err != nil {
		return Outcome{}, err
	}
	if err := call(i.Hook, "baseline.max"); err != nil {
		return Outcome{}, err
	}
	if err := switchLink(i.Layout.LastGood(), dir); err != nil {
		return Outcome{}, err
	}
	if err := call(i.Hook, "baseline.lastgood"); err != nil {
		return Outcome{}, err
	}
	if err := launcher.publish(i.Layout); err != nil {
		return Outcome{}, err
	}
	if err := switchLink(i.Layout.Current(), dir); err != nil {
		return Outcome{}, err
	}
	if err := call(i.Hook, "baseline.current"); err != nil {
		return Outcome{}, err
	}
	if err := st.ClearPending(); err != nil {
		return Outcome{}, err
	}
	out := Outcome{Kind: OutcomeSwitched, Label: m.Release, Serial: m.Serial}
	return out, st.SetStatus(StateCurrent, "", m.Release, m.Serial, now)
}

// repairLastGood gives the current release a last-good link when it has none, and no pending record names a release.
// That is the state a first install leaves when it stops after its current switch; the next install completes it. A
// last-good that exists and is complete is left alone, and so is a pending release, which the shim and Confirm settle.
func (i Installer) repairLastGood(st State, m personalrelease.Manifest) error {
	p, err := st.Pending()
	if err != nil || p != nil {
		return err
	}
	cur, err := linkTarget(i.Layout.Current())
	if err != nil || cur != versionName(m.Release, m.Serial) {
		return err
	}
	lg, err := linkTarget(i.Layout.LastGood())
	if err != nil {
		return err
	}
	if lg != "" && regularFile(filepath.Join(i.Layout.Versions(), lg, completeName)) {
		return nil
	}
	return switchLink(i.Layout.LastGood(), i.Layout.Version(m.Release, m.Serial))
}
