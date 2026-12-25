package personalupdate

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
)

// State is the updater's state directory. Every file is written atomically with fsync, and every file is optional:
// an absent file means its default. The files are:
//
//	origins/<id>/max-serial  the highest serial installed or recorded for the feed origin whose id is <id>; decimal, default 0
//	origins/<id>/rejected    one serial per line that failed confirmation, for that origin
//	origins/<id>/origin      the canonical feed address of <id>, for the owner's eyes; the program does not read it
//	max-serial, rejected     the same two records from before the serial was kept per origin (D-175): while state/origin
//	                         is missing they are the records. Once it is set they mirror that origin for a program from
//	                         before D-175, which reads and writes only them; this program counts them with the origin's own
//	                         (the higher serial, the united rejections). A move of the address folds them into the old
//	                         origin's directory and rewrites them from the new one's; serials-switch marks a move in progress
//	pending-origin           "<label> <serial> <origin>": the feed origin of the pending release, used by the shim to settle it
//	pending           "<label> <serial> <count>": a switch in progress or an unconfirmed release; the shim counts starts
//	origin            the feed address (https, or http on loopback), one line
//	keys              the signed key transitions that verified updates stored (keysWire); the keys are walked again on load
//	status            the last observed state, as JSON (see Status)
//	retry             the failed payload candidate and its next time, as JSON (see Retry)
//	update-requested  "<label> <serial> <manifest SHA-256>": a staged release waiting for a safe moment to switch
//	lock, worker.lock advisory locks; worker.lock is held by a running worker for its whole life
type State struct {
	// Dir is the state directory.
	Dir string
}

// Pending is a switch in progress or an unconfirmed release, with the number of starts that ran it.
type Pending struct {
	// Label is the 12-digit label of the candidate.
	Label string
	// Serial is the serial of the candidate.
	Serial uint64
	// Count is the number of starts since the switch that did not confirm the candidate.
	Count int
}

// Status is the last state of the updater, shown to the owner of the computer and to the panel.
type Status struct {
	// State is one of current, pending, deferred, disabled or failed.
	State string `json:"state"`
	// Reason is a short code from a closed list; it is empty when nothing needs explaining.
	Reason string `json:"reason,omitempty"`
	// Since is the time the state last changed.
	Since time.Time `json:"since"`
	// Label is the label of the release the status is about, when there is one.
	Label string `json:"label,omitempty"`
	// Serial is the serial of the release the status is about, when there is one.
	Serial uint64 `json:"serial,omitempty"`
}

// Retry is the candidate whose payload failed, with the number of failures and the earliest next attempt.
type Retry struct {
	// Label is the label of the candidate.
	Label string `json:"label"`
	// Serial is the serial of the candidate.
	Serial uint64 `json:"serial"`
	// Failures is the number of failed payload attempts in a row.
	Failures int `json:"failures"`
	// NextAt is the earliest time of the next automatic attempt.
	NextAt time.Time `json:"next_at"`
}

// Lock is an exclusive advisory lock on one file of the state directory. The kernel releases it when the process
// exits, so a crash never leaves it held.
type Lock struct {
	f *os.File
}

// Release unlocks and closes the file.
func (l *Lock) Release() error {
	if l == nil || l.f == nil {
		return nil
	}
	err := syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	cerr := l.f.Close()
	if err != nil {
		return fmt.Errorf("unlock: %w", err)
	}
	return cerr
}

// TryLock takes the exclusive lock on the named file without waiting. It returns false when another process holds it.
func (s State) TryLock(name string) (*Lock, bool, error) {
	return s.lockFile(name, syscall.LOCK_EX|syscall.LOCK_NB)
}

// lockStep is the pause between two attempts of LockContext.
const lockStep = 50 * time.Millisecond

// LockContext takes the exclusive lock on the named file and waits for the holder to release it. The wait is a series of
// non-blocking attempts, so it ends with ctx: a stop never waits on a lock that another process holds (IMPL-059 B15c).
func (s State) LockContext(ctx context.Context, name string) (*Lock, error) {
	for {
		l, ok, err := s.TryLock(name)
		if err != nil {
			return nil, err
		}
		if ok {
			return l, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lockStep):
		}
	}
}

// lockFile opens the named lock file and applies flock with the given operation. The bool is false only for a
// non-blocking attempt that found the lock held.
func (s State) lockFile(name string, op int) (*Lock, bool, error) {
	if err := s.checkStateDir(); err != nil {
		return nil, false, err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return nil, false, fmt.Errorf("create state directory: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(s.Dir, name), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // a lock file of the state directory; a link is refused
	if err != nil {
		return nil, false, fmt.Errorf("open %s: %w", name, err)
	}
	if err := syscall.Flock(int(f.Fd()), op); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("lock %s: %w", name, err)
	}
	return &Lock{f: f}, true, nil
}

// checkStateDir refuses a state directory that is a symbolic link. A missing directory is fine: the caller creates it.
func (s State) checkStateDir() error {
	info, err := os.Lstat(s.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check state directory: %w", err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s", ErrLink, s.Dir)
	}
	return nil
}

// read returns the content of a state file, or nil when the file does not exist. The file is opened without
// following a link, and it must be a regular file (readRegular).
func (s State) read(name string) ([]byte, error) {
	if err := s.checkStateDir(); err != nil {
		return nil, err
	}
	data, err := readRegular(filepath.Join(s.Dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	return data, nil
}

// write replaces a state file atomically: a new file with a random name is written, fsynced and renamed over the old
// one (writeFileAtomic), so a link at the name is replaced and never written through.
func (s State) write(name string, data []byte) error {
	if err := s.checkStateDir(); err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return fmt.Errorf("create state directory: %w", err)
	}
	return writeFileAtomic(filepath.Join(s.Dir, name), data)
}

// remove deletes a state file; a missing file is not an error. A link at the name is removed, not followed.
func (s State) remove(name string) error {
	if err := s.checkStateDir(); err != nil {
		return err
	}
	err := os.Remove(filepath.Join(s.Dir, name))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", name, err)
	}
	return syncDir(s.Dir)
}

// originsDir is the directory of state/ that holds one subdirectory per feed origin (D-175).
const originsDir = "origins"

// canonicalOrigin is the form of a feed address that keys the per-origin records: no surrounding space, no trailing
// slash, lower case. The shim computes the same text from state/origin (shim.sh serial_dir), so the two agree on the
// directory.
func canonicalOrigin(text string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(text), "/"))
}

// originID is the name of the directory of an origin: the first 16 hex digits of sha256 over its canonical text.
func originID(canon string) string {
	sum := sha256.Sum256([]byte(canon))
	return hex.EncodeToString(sum[:8])
}

// scopeDir returns the directory, relative to the state directory, that holds the serial records of an origin given in
// its canonical form. The empty origin is the state directory itself, where the records of a computer with no recorded
// origin (and the records from before D-175) live.
func scopeDir(canon string) string {
	if canon == "" {
		return ""
	}
	return filepath.Join(originsDir, originID(canon))
}

// checkScope refuses a link on the way to the directory of an origin. A missing directory is fine: the writer creates it.
func (s State) checkScope(canon string) error {
	if err := s.checkStateDir(); err != nil {
		return err
	}
	if canon == "" {
		return nil
	}
	cur := s.Dir
	for _, part := range []string{originsDir, originID(canon)} {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("check %s: %w", cur, err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", ErrLink, cur)
		}
	}
	return nil
}

// readScoped returns the content of a record of an origin's directory, or nil when it does not exist.
func (s State) readScoped(canon, name string) ([]byte, error) {
	if err := s.checkScope(canon); err != nil {
		return nil, err
	}
	return s.read(filepath.Join(scopeDir(canon), name))
}

// writeScoped replaces a record of an origin's directory atomically; the directory is created (mode 700) with a note of
// the address it belongs to.
func (s State) writeScoped(canon, name string, data []byte) error {
	if err := s.checkScope(canon); err != nil {
		return err
	}
	if canon != "" {
		dir := filepath.Join(s.Dir, scopeDir(canon))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create %s: %w", scopeDir(canon), err)
		}
		if note := filepath.Join(dir, "origin"); !fileExists(note) {
			if err := writeFileAtomic(note, []byte(canon+"\n")); err != nil {
				return err
			}
		}
	}
	return s.write(filepath.Join(scopeDir(canon), name), data)
}

// recordedOrigin returns the canonical form of state/origin, or "" when no origin is recorded.
func (s State) recordedOrigin() (string, error) {
	text, err := s.Origin()
	if errors.Is(err, ErrNoOrigin) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return canonicalOrigin(text), nil
}

// parseSerial reads the decimal serial of a record; found is false when the record does not exist.
func parseSerial(data []byte) (serial uint64, found bool, err error) {
	if data == nil {
		return 0, false, nil
	}
	v, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("max-serial is not a number: %w", err)
	}
	return v, true, nil
}

// parseRejected reads the rejected serials of a record; found is false when the record does not exist.
func parseRejected(data []byte) (serials []uint64, found bool, err error) {
	if data == nil {
		return nil, false, nil
	}
	var out []uint64
	for _, line := range trimLines(data) {
		v, err := strconv.ParseUint(line, 10, 64)
		if err != nil {
			return nil, false, fmt.Errorf("rejected serial %q is not a number: %w", line, err)
		}
		out = append(out, v)
	}
	return out, true, nil
}

// legacyApplies reports whether the records of the state directory itself (max-serial and rejected) belong to the origin.
// They are what a worker or shim from before D-175 reads and writes, and that program has one record for the one server it
// talks to, so they always mirror the recorded origin: SetOrigin folds them into the old origin's directory and rewrites them
// from the new origin's when the address moves. They belong to the recorded origin, or to any origin while none is recorded.
func (s State) legacyApplies(canon string) (bool, error) {
	rec, err := s.recordedOrigin()
	if err != nil {
		return false, err
	}
	return rec == "" || rec == canon, nil
}

// maxOf returns the highest serial of an origin given in its canonical form; "" names the state directory's own record. For
// the recorded origin the record of the state directory counts too, so that a serial that a program from before D-175
// recorded there is never ignored.
func (s State) maxOf(canon string) (uint64, error) {
	v, _, err := s.readSerialOf(canon)
	if err != nil || canon == "" {
		return v, err
	}
	if ok, err := s.legacyApplies(canon); err != nil || !ok {
		return v, err
	}
	root, _, err := s.readSerialOf("")
	return max(v, root), err
}

// readSerialOf reads the max-serial record of exactly one directory.
func (s State) readSerialOf(canon string) (serial uint64, found bool, err error) {
	data, err := s.readScoped(canon, "max-serial")
	if err != nil {
		return 0, false, err
	}
	return parseSerial(data)
}

// rejectedOf is maxOf for the rejected record: for the recorded origin the rejected serials of the state directory are united
// with those of its directory.
func (s State) rejectedOf(canon string) ([]uint64, error) {
	v, _, err := s.readRejectedOf(canon)
	if err != nil || canon == "" {
		return v, err
	}
	if ok, err := s.legacyApplies(canon); err != nil || !ok {
		return v, err
	}
	root, _, err := s.readRejectedOf("")
	if err != nil {
		return nil, err
	}
	return unionSerials(v, root), nil
}

// unionSerials returns the sorted serials of both lists without repeats.
func unionSerials(a, b []uint64) []uint64 {
	return slices.Compact(slices.Sorted(slices.Values(slices.Concat(a, b))))
}

// serialLines is the text of a rejected record.
func serialLines(list []uint64) []byte {
	var text strings.Builder
	for _, v := range list {
		text.WriteString(strconv.FormatUint(v, 10) + "\n")
	}
	return []byte(text.String())
}

// readRejectedOf reads the rejected record of exactly one directory.
func (s State) readRejectedOf(canon string) (serials []uint64, found bool, err error) {
	data, err := s.readScoped(canon, "rejected")
	if err != nil {
		return nil, false, err
	}
	return parseRejected(data)
}

// setMaxOf records the highest serial of an origin; it never lowers the recorded value.
func (s State) setMaxOf(canon string, v uint64) error {
	cur, err := s.maxOf(canon)
	if err != nil {
		return err
	}
	if v <= cur {
		// Nothing to record for the origin, but the record a program from before D-175 reads must not lag behind it.
		if canon == "" {
			return nil
		}
		return s.raiseLegacy(v)
	}
	if err := s.writeScoped(canon, "max-serial", []byte(strconv.FormatUint(v, 10)+"\n")); err != nil {
		return err
	}
	if canon == "" {
		return nil
	}
	return s.raiseLegacy(v)
}

// raiseLegacy raises the max-serial of the state directory itself to v. It mirrors the recorded origin for a program from
// before D-175, which reads only that file: it never lowers the record, and it creates it when it is missing.
func (s State) raiseLegacy(v uint64) error {
	cur, _, err := s.readSerialOf("")
	if err != nil || v <= cur {
		return err
	}
	return s.write("max-serial", []byte(strconv.FormatUint(v, 10)+"\n"))
}

// feedKey returns the canonical key of an address that a caller names: it must pass ParseOrigin.
func feedKey(origin string) (string, error) {
	if _, err := ParseOrigin(origin); err != nil {
		return "", err
	}
	return canonicalOrigin(origin), nil
}

// MaxSerial returns the highest serial installed or recorded for the origin that state/origin names; 0 when none is
// recorded. The serial is kept per origin (D-175): a serial of another origin never counts.
func (s State) MaxSerial() (uint64, error) {
	rec, err := s.recordedOrigin()
	if err != nil {
		return 0, err
	}
	return s.maxOf(rec)
}

// MaxSerialFor returns the highest serial recorded for the named origin, which need not be the recorded one.
func (s State) MaxSerialFor(origin string) (uint64, error) {
	canon, err := feedKey(origin)
	if err != nil {
		return 0, err
	}
	return s.maxOf(canon)
}

// SetMaxSerial records the highest serial of the origin that state/origin names. It never lowers the recorded value.
func (s State) SetMaxSerial(v uint64) error {
	rec, err := s.recordedOrigin()
	if err != nil {
		return err
	}
	return s.setMaxOf(rec, v)
}

// Rejected returns the serials of the recorded origin that failed confirmation; a serial in this list is never
// installed again from that origin.
func (s State) Rejected() ([]uint64, error) {
	rec, err := s.recordedOrigin()
	if err != nil {
		return nil, err
	}
	return s.rejectedOf(rec)
}

// RejectedFor returns the rejected serials of the named origin.
func (s State) RejectedFor(origin string) ([]uint64, error) {
	canon, err := feedKey(origin)
	if err != nil {
		return nil, err
	}
	return s.rejectedOf(canon)
}

// MigrateSerials makes the per-origin records of the recorded origin complete: it finishes an interrupted move of the address,
// folds into them what a program from before D-175 wrote to the state directory, and gives a pending release that has no
// origin the recorded one. It is a no-op while no origin is recorded. The caller holds the state lock.
func (s State) MigrateSerials() error {
	rec, err := s.recordedOrigin()
	if err != nil {
		return err
	}
	if err := s.recoverSwitch(rec); err != nil {
		return err
	}
	if rec == "" {
		return nil
	}
	if err := s.foldLegacy(rec); err != nil {
		return err
	}
	return s.adoptPending(rec)
}

// foldLegacy folds the records of the state directory itself into the origin's directory: the highest serial is kept and the
// rejected serials are united. The records of the state directory are left as they are (a program from before D-175 still
// reads them), and nothing is written when the origin's directory already has everything.
func (s State) foldLegacy(canon string) error {
	legacyMax, haveMax, err := s.readSerialOf("")
	if err != nil {
		return err
	}
	legacyRej, haveRej, err := s.readRejectedOf("")
	if err != nil {
		return err
	}
	if haveMax {
		cur, found, err := s.readSerialOf(canon)
		if err != nil {
			return err
		}
		if !found || legacyMax > cur {
			if err := s.writeScoped(canon, "max-serial", []byte(strconv.FormatUint(max(cur, legacyMax), 10)+"\n")); err != nil {
				return err
			}
		}
	}
	if haveRej {
		cur, _, err := s.readRejectedOf(canon)
		if err != nil {
			return err
		}
		if all := unionSerials(cur, legacyRej); !slices.Equal(all, cur) {
			return s.writeScoped(canon, "rejected", serialLines(all))
		}
	}
	return nil
}

// mirrorLegacy rewrites the records of the state directory itself from the origin's directory, so that a program from before
// D-175 compares with the records of the server it will talk to. It runs when the address moves, and only after foldLegacy
// kept what the old records held. A record the origin does not have is removed.
func (s State) mirrorLegacy(canon string) error {
	v, haveMax, err := s.readSerialOf(canon)
	if err != nil {
		return err
	}
	rejected, haveRej, err := s.readRejectedOf(canon)
	if err != nil {
		return err
	}
	if haveMax {
		err = s.write("max-serial", []byte(strconv.FormatUint(v, 10)+"\n"))
	} else {
		err = s.remove("max-serial")
	}
	if err != nil {
		return err
	}
	if haveRej {
		return s.write("rejected", serialLines(rejected))
	}
	return s.remove("rejected")
}

// switchName is the state file that records a move of the address in progress: "<from> <to>". The records of the state directory
// are rewritten before state/origin, and two files cannot change at once, so a crash between them is undone from this line.
const switchName = "serials-switch"

// recoverSwitch finishes the bookkeeping of a move that a crash interrupted. While state/origin still names the old origin the
// records of the state directory are rewritten back from it (the old origin's directory holds everything: foldLegacy ran
// first); once it names the new one they are already the new origin's.
func (s State) recoverSwitch(rec string) error {
	data, err := s.read(switchName)
	if err != nil || data == nil {
		return err
	}
	if fields := strings.Fields(string(data)); len(fields) == 2 && rec != "" && rec == fields[0] {
		if err := s.mirrorLegacy(rec); err != nil {
			return err
		}
	}
	return s.remove(switchName)
}

// Pending returns the pending switch or nil when none is recorded.
func (s State) Pending() (*Pending, error) {
	data, err := s.read("pending")
	if err != nil || data == nil {
		return nil, err
	}
	fields := strings.Fields(string(data))
	if len(fields) != 3 {
		return nil, errors.New("pending has the wrong shape")
	}
	serial, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return nil, fmt.Errorf("pending serial: %w", err)
	}
	count, err := strconv.Atoi(fields[2])
	if err != nil || count < 0 {
		return nil, errors.New("pending count is not a number")
	}
	return &Pending{Label: fields[0], Serial: serial, Count: count}, nil
}

// pendingOriginName is the state file that names the feed origin of the pending release: "<label> <serial> <origin>". The
// shim settles a pending release (a roll-forward, a rejection) with the records of that origin, not of the one that
// state/origin holds by then, because an install of another server records its address before it applies its release. The
// line names the release too, so a file left from an earlier release is never taken for the current one.
const pendingOriginName = "pending-origin"

// SetPending records a switch in progress, with the origin it belongs to (the recorded one). The pending record is written
// first and its origin after it: a crash between them leaves a pending release whose origin line names another release, and
// the shim then falls back to state/origin, which is right because a release is always switched to after the address of its
// server is recorded. The other order would leave the old release beside the new one's origin and settle it with the wrong
// server's records.
func (s State) SetPending(p Pending) error {
	rec, err := s.recordedOrigin()
	if err != nil {
		return err
	}
	if err := s.write("pending", []byte(fmt.Sprintf("%s %d %d\n", p.Label, p.Serial, p.Count))); err != nil {
		return err
	}
	if rec == "" {
		return s.remove(pendingOriginName)
	}
	return s.write(pendingOriginName, []byte(fmt.Sprintf("%s %d %s\n", p.Label, p.Serial, rec)))
}

// ClearPending removes the pending record and the origin that goes with it; a missing record is not an error.
func (s State) ClearPending() error {
	if err := s.remove("pending"); err != nil {
		return err
	}
	return s.remove(pendingOriginName)
}

// PendingOrigin returns the canonical origin recorded for the pending release, or "" when there is no pending release, no
// record, or a record that names another release (a pending record from before D-175 has none).
func (s State) PendingOrigin() (string, error) {
	p, err := s.Pending()
	if err != nil || p == nil {
		return "", err
	}
	data, err := s.read(pendingOriginName)
	if err != nil || data == nil {
		return "", err
	}
	fields := strings.Fields(string(data))
	if len(fields) != 3 || fields[0] != p.Label || fields[1] != strconv.FormatUint(p.Serial, 10) {
		return "", nil
	}
	return fields[2], nil
}

// adoptPending records the origin for a pending release that has none, so that the release stays with the origin it came
// from when state/origin changes. It does nothing without a pending release or when the record exists.
func (s State) adoptPending(canon string) error {
	if canon == "" {
		return nil
	}
	p, err := s.Pending()
	if err != nil || p == nil {
		return err
	}
	have, err := s.PendingOrigin()
	if err != nil || have != "" {
		return err
	}
	return s.write(pendingOriginName, []byte(fmt.Sprintf("%s %d %s\n", p.Label, p.Serial, canon)))
}

// Origin returns the feed address that state/origin holds. It returns ErrNoOrigin when the file is missing.
func (s State) Origin() (string, error) {
	data, err := s.read("origin")
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return "", ErrNoOrigin
	}
	return text, nil
}

// SetOrigin records the feed address after it passes ParseOrigin, in its canonical form (canonicalOrigin). The serial
// records are per origin (D-175), so a different address starts with that origin's own highest serial. The records of the
// state directory itself, which a program from before D-175 reads, are first folded into the old origin's directory and then,
// when the address moves, rewritten from the new origin's, so that such a program compares with the server it will talk to
// and never with the old one's higher serial; within one origin they never go down.
func (s State) SetOrigin(text string) error {
	canon, err := feedKey(text)
	if err != nil {
		return err
	}
	from, err := s.recordedOrigin()
	if err != nil {
		return err
	}
	if err := s.recoverSwitch(from); err != nil {
		return err
	}
	if from == "" {
		from = canon
	}
	if err := s.foldLegacy(from); err != nil {
		return err
	}
	// A pending release stays with the origin it came from, and a staged request of the old origin is dropped: the install
	// that moves the address stages its own release.
	if err := s.adoptPending(from); err != nil {
		return err
	}
	if from == canon {
		return s.write("origin", []byte(canon+"\n"))
	}
	if err := s.ClearRequest(); err != nil {
		return err
	}
	if err := s.write(switchName, []byte(from+" "+canon+"\n")); err != nil {
		return err
	}
	if err := s.mirrorLegacy(canon); err != nil {
		return err
	}
	if err := s.write("origin", []byte(canon+"\n")); err != nil {
		return err
	}
	return s.remove(switchName)
}

// keysWire is the form of state/keys: the signed key transitions that verified updates stored, in chain order. The
// keys themselves are not stored: Trusted walks the transitions again from the built-in keys on every load.
type keysWire struct {
	Schema      int              `json:"schema"`
	Transitions []transitionWire `json:"transitions"`
}

// transitionWire is one stored transition: the base64 of keys/<n>.json and of keys/<n>.json.sig, byte for byte, because
// a signature covers the exact bytes.
type transitionWire struct {
	Doc string `json:"doc"`
	Sig string `json:"sig"`
}

// StoredChain returns the signed key transitions that state/keys holds, in chain order. A missing file is an empty
// chain. The file is read without following a link.
func (s State) StoredChain() ([]personalrelease.SignedTransition, error) {
	data, err := s.read("keys")
	if err != nil || data == nil {
		return nil, err
	}
	var w keysWire
	if err := json.Unmarshal(data, &w); err != nil {
		return nil, fmt.Errorf("keys: %w", err)
	}
	if w.Schema != 1 {
		return nil, fmt.Errorf("keys: schema %d is not known", w.Schema)
	}
	out := make([]personalrelease.SignedTransition, 0, len(w.Transitions))
	for _, t := range w.Transitions {
		raw, err := base64.StdEncoding.DecodeString(t.Doc)
		if err != nil {
			return nil, fmt.Errorf("keys: transition document: %w", err)
		}
		sig, err := base64.StdEncoding.DecodeString(t.Sig)
		if err != nil {
			return nil, fmt.Errorf("keys: transition signature: %w", err)
		}
		out = append(out, personalrelease.SignedTransition{Raw: raw, SigText: sig})
	}
	return out, nil
}

// SetStoredChain records the verified transitions. Callers pass only transitions that Trusted or Trust verified, so
// that a stored key always has its transition beside it.
func (s State) SetStoredChain(chain []personalrelease.SignedTransition) error {
	w := keysWire{Schema: 1, Transitions: make([]transitionWire, 0, len(chain))}
	for _, t := range chain {
		w.Transitions = append(w.Transitions, transitionWire{
			Doc: base64.StdEncoding.EncodeToString(t.Raw),
			Sig: base64.StdEncoding.EncodeToString(t.SigText),
		})
	}
	data, err := json.Marshal(w)
	if err != nil {
		return fmt.Errorf("encode keys: %w", err)
	}
	return s.write("keys", append(data, '\n'))
}

// Status returns the last recorded status, or nil when none is recorded.
func (s State) Status() (*Status, error) {
	data, err := s.read("status")
	if err != nil || data == nil {
		return nil, err
	}
	var st Status
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("status: %w", err)
	}
	return &st, nil
}

// SetStatus records a state. The time of the state is kept while the state and its reason stay the same.
func (s State) SetStatus(state, reason, label string, serial uint64, now time.Time) error {
	since := now
	if cur, err := s.Status(); err == nil && cur != nil && cur.State == state && cur.Reason == reason && !cur.Since.IsZero() {
		since = cur.Since
	}
	data, err := json.Marshal(Status{State: state, Reason: reason, Since: since.UTC(), Label: label, Serial: serial})
	if err != nil {
		return fmt.Errorf("encode status: %w", err)
	}
	return s.write("status", append(data, '\n'))
}

// Retry returns the failed candidate, or nil when none is recorded.
func (s State) Retry() (*Retry, error) {
	data, err := s.read("retry")
	if err != nil || data == nil {
		return nil, err
	}
	var r Retry
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("retry: %w", err)
	}
	return &r, nil
}

// SetRetry records a failed candidate and its next attempt.
func (s State) SetRetry(r Retry) error {
	data, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("encode retry: %w", err)
	}
	return s.write("retry", append(data, '\n'))
}

// ClearRetry removes the failed candidate record; a missing record is not an error.
func (s State) ClearRetry() error {
	return s.remove("retry")
}

// Request returns the staged release that waits for a safe moment, with ok false when none is requested.
func (s State) Request() (label string, serial uint64, ok bool, err error) {
	label, serial, _, ok, err = s.readRequest()
	return label, serial, ok, err
}

func (s State) readRequest() (label string, serial uint64, digest string, ok bool, err error) {
	if err := s.checkStateDir(); err != nil {
		return "", 0, "", false, err
	}
	data, err := readRegularCapped(filepath.Join(s.Dir, "update-requested"), 1024)
	if errors.Is(err, os.ErrNotExist) {
		return "", 0, "", false, nil
	}
	if err != nil {
		return "", 0, "", false, err
	}
	fields := strings.Fields(string(data))
	if len(fields) != 2 && len(fields) != 3 {
		return "", 0, "", false, errors.New("update-requested has the wrong shape")
	}
	serial, err = strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return "", 0, "", false, fmt.Errorf("update-requested serial: %w", err)
	}
	if len(fields) == 3 {
		digest = fields[2]
		if raw, err := hex.DecodeString(digest); err != nil || len(raw) != sha256.Size || strings.ToLower(digest) != digest {
			return "", 0, "", false, errors.New("update-requested has an invalid manifest digest")
		}
	}
	return fields[0], serial, digest, true, nil
}

// SetRequest records a staged release that waits for a safe moment to switch. The caller holds the state lock: the updater
// writes the request and its owner marker in one locked section, so no other owner can write between them (IMPL-059 B15c).
// manual says that the owner asked for the release, which marks the request and gives it a ceiling that starts now. Asking
// again for the release that is already recorded keeps the file and so its time, so the ceiling of an automatic request
// counts from the first request, not from each check. A different release replaces the request and its marker.
func (s State) SetRequest(label string, serial uint64, manual bool) error {
	return s.setRequest(label, serial, "", manual)
}

// SetVerifiedRequest records a deferred request bound to the exact verified manifest bytes.
func (s State) SetVerifiedRequest(label string, serial uint64, raw []byte, manual bool) error {
	return s.setRequest(label, serial, manifestDigest(raw), manual)
}

func (s State) setRequest(label string, serial uint64, digest string, manual bool) error {
	cur, curSerial, curDigest, ok, err := s.readRequest()
	same := err == nil && ok && cur == label && curSerial == serial && curDigest == digest
	if !same || manual {
		line := fmt.Sprintf("%s %d", label, serial)
		if digest != "" {
			line += " " + digest
		}
		if err := s.write("update-requested", []byte(line+"\n")); err != nil {
			return err
		}
	}
	if manual {
		return s.write(manualName, []byte("manual\n"))
	}
	if !same {
		return s.remove(manualName)
	}
	return nil
}

// ClearRequest removes the request and its owner marker; a missing request is not an error.
func (s State) ClearRequest() error {
	if err := s.remove(manualName); err != nil {
		return err
	}
	return s.remove("update-requested")
}

// manualName is the marker that a request was made by the owner's own update command (IMPL-059 B15c). The worker waits
// for live work sessions an hour after such a request and a day after an automatic one.
const manualName = "update-manual"

// RequestedAt returns when the staged release was requested (the time the request file was written); ok is false when
// no request is recorded.
func (s State) RequestedAt() (at time.Time, ok bool, err error) {
	if err := s.checkStateDir(); err != nil {
		return time.Time{}, false, err
	}
	info, err := os.Lstat(filepath.Join(s.Dir, "update-requested"))
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("stat update-requested: %w", err)
	}
	return info.ModTime(), true, nil
}

// ManualRequest reports whether the recorded request came from the owner's update command.
func (s State) ManualRequest() (bool, error) {
	data, err := s.read(manualName)
	return data != nil, err
}
