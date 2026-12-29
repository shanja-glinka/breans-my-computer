package personalupdate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
)

// Outcome kinds of one update check.
const (
	// OutcomeDisabled means no key is built into the program, so updates are off.
	OutcomeDisabled = "disabled"
	// OutcomeCurrent means no newer release is admitted.
	OutcomeCurrent = "current"
	// OutcomeWaiting means the pending release is already current and waits for confirmation.
	OutcomeWaiting = "waiting"
	// OutcomeDeferred means a payload failed and the same candidate is retried at Until.
	OutcomeDeferred = "deferred"
	// OutcomeRequested means the release is staged and waits for the running worker to switch at a safe moment.
	OutcomeRequested = "requested"
	// OutcomeSwitched means the release is staged and current, and the next start runs it.
	OutcomeSwitched = "switched"
)

// Outcome describes what one check did.
type Outcome struct {
	// Kind is one of the Outcome constants.
	Kind string
	// Label and Serial name the release that the outcome is about, when there is one.
	Label string
	// Serial is the serial of that release.
	Serial uint64
	// Until is the earliest next automatic attempt when Kind is OutcomeDeferred.
	Until time.Time
}

// Updater checks the feed, stages a newer release and switches to it. One Execute is one check.
type Updater struct {
	// Layout is the directory layout of the program.
	Layout Layout
	// Builtin holds the trusted keys built into the program; an empty set disables updates.
	Builtin personalrelease.KeySet
	// Feed returns the source of the feed at the origin that state/origin names. It is required.
	Feed FeedFunc
	// Now returns the current time; nil uses the system clock.
	Now func() time.Time
	// Hook is called at the boundaries of the staging and the switch; nil in production.
	Hook Hook
}

// Execute runs one check of the feed. A manual check ignores the retry time. The check
// refuses a manifest that does not verify before any byte changes; it stages a newer admitted release; and it switches
// to it when no worker is running, or records an update request when one is. ErrBusy means another updater holds the
// state lock. A payload failure returns the error together with an OutcomeDeferred outcome.
func (u Updater) Execute(ctx context.Context, manual bool) (Outcome, error) {
	now := clock(u.Now)
	if err := u.Layout.Prepare(); err != nil {
		return Outcome{}, err
	}
	st := u.Layout.State()
	lock, ok, err := st.TryLock("lock")
	if err != nil {
		return Outcome{}, err
	}
	if !ok {
		return Outcome{}, ErrBusy
	}
	defer func() { _ = lock.Release() }()

	// The serial records are per origin (D-175); the check reads the feed of state/origin and compares with that origin's records.
	if err := st.MigrateSerials(); err != nil {
		return Outcome{}, err
	}
	storedChain, err := st.StoredChain()
	if err != nil {
		return Outcome{}, err
	}
	anchors, kept, err := Trusted(u.Builtin, storedChain)
	if err != nil {
		return Outcome{}, u.fail(st, now, "trust", "", 0, err)
	}
	if len(anchors) == 0 {
		if err := st.SetStatus(StateDisabled, "no_key", "", 0, now); err != nil {
			return Outcome{}, err
		}
		return Outcome{Kind: OutcomeDisabled}, nil
	}
	origin, err := st.Origin()
	if err != nil {
		return Outcome{}, u.fail(st, now, "origin", "", 0, err)
	}
	retry, err := st.Retry()
	if err != nil {
		return Outcome{}, err
	}
	if !manual && retry != nil && now.Before(retry.NextAt) {
		return Outcome{Kind: OutcomeDeferred, Label: retry.Label, Serial: retry.Serial, Until: retry.NextAt}, nil
	}
	if u.Feed == nil {
		return Outcome{}, errors.New("personal update: no feed source is wired")
	}
	src, err := u.Feed(origin)
	if err != nil {
		return Outcome{}, u.fail(st, now, "origin", "", 0, err)
	}
	m, raw, sig, chain, err := u.feed(ctx, src, anchors)
	// The transitions that verified are kept even when the manifest does not: their progress is not read again.
	if serr := st.SetStoredChain(slices.Concat(kept, chain)); serr != nil {
		return Outcome{}, serr
	}
	if err != nil {
		if errors.Is(err, ErrTrust) {
			return Outcome{}, u.fail(st, now, "trust", "", 0, err)
		}
		return Outcome{}, err
	}
	// A retry candidate is kept only while it is the newest release that the feed publishes.
	if retry != nil && (retry.Label != m.Release || retry.Serial != m.Serial) {
		if err := u.abandon(st, *retry); err != nil {
			return Outcome{}, err
		}
	}
	maxSerial, err := st.MaxSerial()
	if err != nil {
		return Outcome{}, err
	}
	// The installed release is the floor whatever origin the feed comes from: an older serial is a downgrade (IMPL-084 D-191).
	installed, err := installedSerial(u.Layout)
	if err != nil {
		return Outcome{}, err
	}
	maxSerial = max(maxSerial, installed)
	rejected, err := st.Rejected()
	if err != nil {
		return Outcome{}, err
	}
	pending, err := st.Pending()
	if err != nil {
		return Outcome{}, err
	}
	// A pending release of another origin is not this feed's release: its serial is not admitted again here (D-175).
	pendingOrigin, err := st.PendingOrigin()
	if err != nil {
		return Outcome{}, err
	}
	if pending != nil && pendingOrigin != "" && pendingOrigin != canonicalOrigin(origin) {
		pending = nil
	}
	var pendingSerial uint64
	if pending != nil {
		pendingSerial = pending.Serial
	}
	if err := personalrelease.Admit(m.Serial, maxSerial, rejected, pendingSerial); err != nil {
		if errors.Is(err, personalrelease.ErrStale) || errors.Is(err, personalrelease.ErrRejected) {
			// A release staged by an older updater may be current but lack a newly understood optional payload such as
			// WORKCORE.md. Complete only the exact signed release already selected by current; never revive a lower serial.
			if errors.Is(err, personalrelease.ErrStale) && m.Serial == maxSerial {
				cur, linkErr := linkTarget(u.Layout.Current())
				if linkErr != nil {
					return Outcome{}, linkErr
				}
				if cur == versionName(m.Release, m.Serial) {
					return u.sameRelease(ctx, st, now, retry, src, m, raw, sig, false)
				}
			}
			return Outcome{Kind: OutcomeCurrent}, st.SetStatus(StateCurrent, "", "", 0, now)
		}
		return Outcome{}, err
	}
	cur, err := linkTarget(u.Layout.Current())
	if err != nil {
		return Outcome{}, err
	}
	if pending != nil && pending.Serial == m.Serial && cur == versionName(m.Release, m.Serial) {
		return u.sameRelease(ctx, st, now, retry, src, m, raw, sig, true)
	}

	if _, err := Stage(ctx, u.Layout, src, m, raw, sig, u.Hook); err != nil {
		if errors.Is(err, ErrPayload) {
			failures := 1
			if retry != nil && retry.Label == m.Release && retry.Serial == m.Serial {
				failures = retry.Failures + 1
			}
			next := now.Add(backoff(failures))
			if err := st.SetRetry(Retry{Label: m.Release, Serial: m.Serial, Failures: failures, NextAt: next}); err != nil {
				return Outcome{}, err
			}
			out := Outcome{Kind: OutcomeDeferred, Label: m.Release, Serial: m.Serial, Until: next}
			return out, u.fail(st, now, "payload", m.Release, m.Serial, err)
		}
		return Outcome{}, err
	}
	if err := st.ClearRetry(); err != nil {
		return Outcome{}, err
	}
	if err := call(u.Hook, "update.staged"); err != nil {
		return Outcome{}, err
	}
	return u.apply(st, now, m, raw, manual)
}

// sameRelease checks and repairs the optional speech command and guide of the version that current already names. A complete version
// may be running, so it must never be passed through Stage, which owns incomplete-version cleanup. Existing payloads
// other than breans-speech and WORKCORE.md are deliberately not read or repaired on this path.
func (u Updater) sameRelease(ctx context.Context, st State, now time.Time, retry *Retry, src Source, m personalrelease.Manifest, raw, sig []byte, pending bool) (Outcome, error) {
	if err := u.repairCurrent(ctx, src, m, raw, sig); err != nil {
		if errors.Is(err, ErrPayload) {
			failures := 1
			if retry != nil && retry.Label == m.Release && retry.Serial == m.Serial {
				failures = retry.Failures + 1
			}
			next := now.Add(backoff(failures))
			if setErr := st.SetRetry(Retry{Label: m.Release, Serial: m.Serial, Failures: failures, NextAt: next}); setErr != nil {
				return Outcome{}, errors.Join(err, setErr)
			}
			out := Outcome{Kind: OutcomeDeferred, Label: m.Release, Serial: m.Serial, Until: next}
			return out, u.fail(st, now, "payload", m.Release, m.Serial, err)
		}
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return Outcome{}, err
		}
		if clearErr := st.ClearRetry(); clearErr != nil {
			return Outcome{}, errors.Join(err, clearErr)
		}
		reason := "guide"
		switch {
		case errors.Is(err, ErrNotComplete):
			reason = "complete"
		case errors.Is(err, ErrTrust):
			reason = "trust"
		case errors.Is(err, ErrDamaged), errors.Is(err, ErrLink):
			reason = "damaged"
		}
		return Outcome{}, u.fail(st, now, reason, m.Release, m.Serial, err)
	}
	if err := st.ClearRetry(); err != nil {
		return Outcome{}, err
	}
	if pending {
		return Outcome{Kind: OutcomeWaiting, Label: m.Release, Serial: m.Serial},
			st.SetStatus(StatePending, "", m.Release, m.Serial, now)
	}
	return Outcome{Kind: OutcomeCurrent, Label: m.Release, Serial: m.Serial},
		st.SetStatus(StateCurrent, "", m.Release, m.Serial, now)
}

// repairCurrent requires the original completion marker and signed release before adding files.
func (u Updater) repairCurrent(ctx context.Context, src Source, m personalrelease.Manifest, raw, sig []byte) error {
	version := versionName(m.Release, m.Serial)
	dir := u.Layout.Version(m.Release, m.Serial)
	if err := u.Layout.checkReal(dir); err != nil {
		return err
	}
	dirInfo, err := os.Lstat(dir)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s", ErrNotComplete, version)
	}
	markerPath := filepath.Join(dir, completeName)
	markerInfo, err := os.Lstat(markerPath)
	if err != nil || !markerInfo.Mode().IsRegular() {
		return fmt.Errorf("%w: %s", ErrNotComplete, version)
	}
	marker, err := readRegularCapped(markerPath, 256)
	if err != nil || !bytes.Equal(marker, []byte(version+"\n")) {
		return fmt.Errorf("%w: %s", ErrNotComplete, version)
	}
	if f := platformFile(m, SpeechProgram, runtime.GOOS, runtime.GOARCH); f != nil {
		if err := matchStoredRelease(dir, raw, sig); err != nil {
			return err
		}
		if _, err := u.ensureSpeech(ctx, dir, *f, src); err != nil {
			return err
		}
	}
	guide, err := workcoreGuidePayload(m)
	if err != nil || guide == nil {
		return err
	}
	if platformFile(m, "workcore", runtime.GOOS, runtime.GOARCH) == nil {
		return fmt.Errorf("%w: WORKCORE.md has no workcore for %s/%s", ErrPayload, runtime.GOOS, runtime.GOARCH)
	}

	guidePath := filepath.Join(dir, guide.plain)
	if err := u.Layout.checkReal(guidePath); err != nil {
		return err
	}
	guideInfo, err := os.Lstat(guidePath)
	if err == nil {
		if guideInfo.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", ErrLink, guidePath)
		}
		return checkInstalled(u.Layout, guidePath, *guide)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("check WORKCORE.md: %w", err)
	}

	if err := matchStoredRelease(dir, raw, sig); err != nil {
		return err
	}
	if err := stageFile(ctx, src, dir, *guide); err != nil {
		return err
	}
	return syncDir(dir)
}

func matchStoredRelease(dir string, raw, sig []byte) error {
	storedRaw, err := readRegularCapped(filepath.Join(dir, "release.json"), personalrelease.MaxManifestBytes)
	if err != nil {
		return fmt.Errorf("%w: read the active release manifest: %w", ErrTrust, err)
	}
	storedSig, err := readRegularCapped(filepath.Join(dir, "release.json.sig"), personalrelease.MaxSignatureBytes+64)
	if err != nil {
		return fmt.Errorf("%w: read the active release signature: %w", ErrTrust, err)
	}
	if !bytes.Equal(storedRaw, raw) || !bytes.Equal(storedSig, sig) {
		return fmt.Errorf("%w: the active release differs from the verified feed", ErrTrust)
	}
	return nil
}

// EnsureSpeech restores only the executable named by the running release. In particular the latest
// feed manifest cannot substitute a different build, even if the publisher has moved on already.
func (u Updater) EnsureSpeech(ctx context.Context, version string) (string, error) {
	m, dir, err := verifiedRelease(u.Layout, u.Builtin, version)
	if err != nil {
		return "", err
	}
	cur, err := linkTarget(u.Layout.Current())
	if err != nil {
		return "", err
	}
	marker, err := readRegularCapped(filepath.Join(dir, completeName), 256)
	if cur != version || err != nil || string(marker) != version+"\n" {
		return "", fmt.Errorf("%w: %s", ErrNotComplete, version)
	}
	f := platformFile(m, SpeechProgram, runtime.GOOS, runtime.GOARCH)
	if f == nil {
		return "", fmt.Errorf("%w: no speech command in %s", ErrPayload, version)
	}
	return u.ensureSpeech(ctx, dir, *f, nil)
}

func repairableSpeech(path string, err error) bool {
	if !errors.Is(err, ErrDamaged) {
		return false
	}
	info, e := os.Lstat(path)
	return errors.Is(e, os.ErrNotExist) || e == nil && info.Mode().IsRegular()
}

func (u Updater) ensureSpeech(ctx context.Context, dir string, f planned, src Source) (string, error) {
	path := filepath.Join(dir, f.plain)
	if err := checkInstalled(u.Layout, path, f); err == nil {
		return path, nil
	} else if !repairableSpeech(path, err) {
		return "", err
	}
	if src == nil {
		origin, err := u.Layout.State().Origin()
		if err != nil {
			return "", err
		}
		if u.Feed == nil {
			return "", errors.New("personal update: no feed source is wired")
		}
		src, err = u.Feed(origin)
		if err != nil {
			return "", err
		}
	}
	if err := stageFile(ctx, src, dir, f); err != nil {
		return "", err
	}
	if err := syncDir(dir); err != nil {
		return "", err
	}
	if err := checkInstalled(u.Layout, path, f); err != nil {
		return "", err
	}
	return path, nil
}

// apply switches to a staged release when no worker is running, and otherwise records the request for the worker, with its
// owner marker when manual is set. The request is written under the state lock that Execute holds (IMPL-059 B15c). The worker
// lock is held by a running worker for its whole life, so taking it here proves that none is running.
func (u Updater) apply(st State, now time.Time, m personalrelease.Manifest, raw []byte, manual bool) (Outcome, error) {
	version := versionName(m.Release, m.Serial)
	digest := manifestDigest(raw)
	wl, free, err := st.TryLock("worker.lock")
	if err != nil {
		return Outcome{}, err
	}
	if !free {
		_, _, stored, err := verifiedReleaseBytes(u.Layout, u.Builtin, version)
		if err != nil {
			return Outcome{}, err
		}
		if err := matchActivationManifest(stored, digest, version); err != nil {
			return Outcome{}, err
		}
		if err := st.SetVerifiedRequest(m.Release, m.Serial, raw, manual); err != nil {
			return Outcome{}, err
		}
		out := Outcome{Kind: OutcomeRequested, Label: m.Release, Serial: m.Serial}
		return out, st.SetStatus(StateDeferred, "running", m.Release, m.Serial, now)
	}
	defer func() { _ = wl.Release() }()
	if err := activate(u.Layout, u.Builtin, m.Release, m.Serial, digest, u.Hook); err != nil {
		return Outcome{}, err
	}
	out := Outcome{Kind: OutcomeSwitched, Label: m.Release, Serial: m.Serial}
	// A release that was already current, with nothing pending, is current and not waiting for a confirmation.
	p, err := st.Pending()
	if err != nil {
		return Outcome{}, err
	}
	state := StateCurrent
	if p != nil {
		state = StatePending
	}
	return out, st.SetStatus(state, "", m.Release, m.Serial, now)
}

// feed returns the manifest that the feed serves now, verified with the trusted keys. Every check reads it: a stored
// manifest is never reused, because the feed moves on and the plain files of the release change with it. The
// transitions that verified are returned even when the manifest does not verify, so that their progress is kept.
func (u Updater) feed(ctx context.Context, src Source, anchors personalrelease.KeySet) (m personalrelease.Manifest, raw, sig []byte, chain []personalrelease.SignedTransition, err error) {
	trusted, chain, err := Trust(ctx, src, anchors)
	if err != nil {
		return personalrelease.Manifest{}, nil, nil, nil, err
	}
	m, raw, sig, err = Manifest(ctx, src, trusted)
	if err != nil {
		return personalrelease.Manifest{}, nil, nil, chain, err
	}
	return m, raw, sig, chain, nil
}

// abandon drops a retry candidate that is no longer the newest release the feed publishes: its partial directory and
// its retry record go, so that the newer release is staged from its own manifest. Nothing else is touched.
func (u Updater) abandon(st State, r Retry) error {
	dir := u.Layout.Version(r.Label, r.Serial) + ".partial"
	if err := u.Layout.checkReal(dir); err != nil {
		return err
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove the abandoned candidate: %w", err)
	}
	return st.ClearRetry()
}

// fail records a failed state and returns the error, so that the caller reports it and the status says why.
func (u Updater) fail(st State, now time.Time, reason, label string, serial uint64, err error) error {
	if serr := st.SetStatus(StateFailed, reason, label, serial, now); serr != nil {
		return errors.Join(err, serr)
	}
	return err
}

// backoff returns the wait before the next attempt after the given number of failures in a row: 15 minutes, doubled
// for each failure, and never more than 6 hours.
func backoff(failures int) time.Duration {
	d := 15 * time.Minute
	for i := 1; i < failures && d < 6*time.Hour; i++ {
		d *= 2
	}
	return min(d, 6*time.Hour)
}

// installedSerial returns the serial of the release that the current link names, 0 when no release is current. It is the
// floor of every install and update, whatever origin the feed comes from: a release older than the installed one is a
// downgrade, and the program has no downgrade (IMPL-084, D-191).
func installedSerial(l Layout) (uint64, error) {
	cur, err := linkTarget(l.Current())
	if err != nil || cur == "" {
		return 0, err
	}
	_, serial, ok := parseVersionName(cur)
	if !ok {
		return 0, fmt.Errorf("personal update: the current release %q is not a version directory", cur)
	}
	return serial, nil
}
