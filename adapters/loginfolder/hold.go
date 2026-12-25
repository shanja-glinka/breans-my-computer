package loginfolder

import (
	"context"
	"errors"
	"io/fs"
	"regexp"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/safefile"
)

// UnprovableUnit is the obligation of a recovery hold whose unproven stop names no launcher
// unit. It can never be proven by the launcher; only an operator lifts it. The host
// application keeps the same word (hostworker.unprovableUnit): a test in cmd/hostworker pins them.
const UnprovableUnit = "unprovable"

// heldError is the error of an activation or a migration refused because the principal's
// folder is under a recovery hold.
type heldError struct{}

func (heldError) Error() string { return "login folder under recovery hold" }

// Held marks the error for the host application, which recognises it by this method and so
// needs no import of this adapter.
func (heldError) Held() bool { return true }

// ErrFolderHeld is returned, inside the principal's exclusive lock, to an activation or a
// migration that would replace the login of a held principal.
var ErrFolderHeld error = heldError{}

// maxHoldTurns bounds the unit ids of one recovery hold.
const maxHoldTurns = 64

// turnPattern is the shape of a launcher turn (unit) id.
var turnPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// A recovery hold (D-92 item 9) is the durable fact that a CLI which used a principal's
// folder has not been proven stopped. It is a host-only file per principal under the
// holds directory, outside the principal store: the agent cannot reach or delete it, and
// it survives a restart of the host worker. The file lists the obligations, one per
// line: a launcher unit whose completion proof is still owed, or [UnprovableUnit] when the
// stop named no unit (or when the state could not be read). The host clears only the units
// it has proven.
//
// The hold is fail-closed. Any state the store cannot read (an unreadable directory or
// file, a file with no readable obligation) holds the principal with [UnprovableUnit], which
// no proof clears. An obligation that could not be written stays in memory, and leaves
// memory only after the durable state without it has been written. A file that cannot be
// read is never overwritten: its unknown content may owe more than the store knows.

// errHoldUnreadable reports a hold file whose content the store cannot know.
var errHoldUnreadable = errors.New("recovery hold state unreadable")

// holdRead is what the store knows of a principal's hold file.
type holdRead struct {
	turns []string
	// exists is true when the file is present, readable or not.
	exists bool
	// unknown is true when the file is present but its obligations cannot be known.
	unknown bool
}

// validObligation reports whether line is an id a hold may carry.
func validObligation(line string) bool {
	return line == UnprovableUnit || turnPattern.MatchString(line)
}

// Hold records that the stop of the given launcher units is not proven for principal. The
// ids are added to those of an earlier hold; ids of another shape are ignored, and a hold
// with no valid id carries [UnprovableUnit]. The obligation is kept in memory first, so a
// failed write still blocks the principal; the write error is returned.
func (s *Store) Hold(ctx context.Context, principal string, turns []string) error {
	if _, err := s.names(principal); err != nil {
		return err
	}
	s.holdMu.Lock()
	defer s.holdMu.Unlock()
	added := slices.DeleteFunc(slices.Clone(turns), func(t string) bool { return !validObligation(t) })
	if len(added) == 0 {
		added = []string{UnprovableUnit}
	}
	s.pending[principal] = union(s.pending[principal], added)
	return s.persistLocked(ctx, principal)
}

// Held reports whether principal is under a recovery hold and, if so, the obligations that
// remain. Memory-only obligations are written to the file again here. A hold state that
// cannot be read holds the principal with [UnprovableUnit].
func (s *Store) Held(ctx context.Context, principal string) (turns []string, held bool, err error) {
	if _, err := s.names(principal); err != nil {
		return nil, false, err
	}
	s.holdMu.Lock()
	defer s.holdMu.Unlock()
	turns, held = s.heldLocked(ctx, principal)
	return turns, held, nil
}

// heldLocked is Held under holdMu. It never reports "not held" for a state it could not read.
func (s *Store) heldLocked(ctx context.Context, principal string) (turns []string, held bool) {
	if len(s.pending[principal]) > 0 {
		// Best effort: the obligations hold in memory whatever the write does.
		_ = s.persistLocked(ctx, principal)
	}
	dir, err := s.holdDir(ctx)
	if err != nil {
		turns = union(s.pending[principal], []string{UnprovableUnit})
		return turns, true
	}
	defer func() { _ = dir.Close() }()
	read := readHold(ctx, dir, principal)
	turns = union(read.turns, s.pending[principal])
	if read.unknown {
		turns = union(turns, []string{UnprovableUnit})
	}
	return turns, read.exists || len(turns) > 0
}

// persistLocked writes the file obligations joined with the memory ones and drops the memory
// ones only once the file holds them. It does not overwrite a file it cannot read.
func (s *Store) persistLocked(ctx context.Context, principal string) error {
	dir, err := s.holdDir(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	read := readHold(ctx, dir, principal)
	if read.unknown {
		return errHoldUnreadable
	}
	all := union(read.turns, s.pending[principal])
	if err := dir.Replace(ctx, principal, encodeHold(all), 0o600); err != nil {
		return err
	}
	delete(s.pending, principal)
	return nil
}

// ClearHold removes the proven obligations from the hold of principal. Obligations added
// meanwhile, [UnprovableUnit] and anything the store cannot read stay: the hold file is
// rewritten with what remains under the hold lock and deleted only when nothing remains.
// An obligation held in memory only (its write failed) is first made durable, and leaves
// memory only after a durable write: while the last write failed the principal stays held
// whatever the proof says (I2).
func (s *Store) ClearHold(ctx context.Context, principal string, proven []string) error {
	if _, err := s.names(principal); err != nil {
		return err
	}
	s.holdMu.Lock()
	defer s.holdMu.Unlock()
	proven = slices.DeleteFunc(slices.Clone(proven), func(t string) bool { return t == UnprovableUnit })
	dir, err := s.holdDir(ctx)
	if err != nil {
		return err // the durable state is unknown: nothing leaves memory
	}
	defer func() { _ = dir.Close() }()
	read := readHold(ctx, dir, principal)
	if read.unknown {
		return errHoldUnreadable
	}
	if len(s.pending[principal]) > 0 {
		all := union(read.turns, s.pending[principal])
		if err := dir.Replace(ctx, principal, encodeHold(all), 0o600); err != nil {
			return err // the memory-only obligations stay, so the principal stays held
		}
		delete(s.pending, principal)
		read = holdRead{turns: all, exists: true}
	}
	remaining := without(read.turns, proven)
	if len(remaining) == 0 {
		if !read.exists {
			return nil
		}
		return dir.Remove(ctx, principal) // on failure the file stays, so the principal stays held
	}
	if len(remaining) == len(read.turns) {
		return nil
	}
	return dir.Replace(ctx, principal, encodeHold(remaining), 0o600)
}

// encodeHold is the file content of a set of obligations. The set is bounded: beyond the
// bound the tail collapses into [UnprovableUnit] rather than being dropped.
func encodeHold(all []string) []byte {
	if len(all) > maxHoldTurns {
		all = append(slices.Clone(all[:maxHoldTurns-1]), UnprovableUnit)
	}
	return []byte(strings.Join(all, "\n") + "\n")
}

// refuseIfHeld returns [ErrFolderHeld] while principal is held. It is called inside the
// principal's exclusive lock, so a hold recorded while the activation waited for that lock
// (by a probe that held the folder shared) is seen before the login is replaced.
func (s *Store) refuseIfHeld(ctx context.Context, principal string) error {
	s.holdMu.Lock()
	defer s.holdMu.Unlock()
	if _, held := s.heldLocked(ctx, principal); held {
		return ErrFolderHeld
	}
	return nil
}

// holdDir opens the host-only holds directory, creating it 0700 when missing.
func (s *Store) holdDir(ctx context.Context) (*safefile.Dir, error) {
	if err := mkdirPrivate(s.holds); err != nil {
		return nil, err
	}
	return safefile.Open(ctx, s.holds)
}

// readHold reads principal's hold file. A missing file is no hold; a file that cannot be read,
// or that holds no readable obligation, is a hold of unknown content.
func readHold(ctx context.Context, dir *safefile.Dir, principal string) holdRead {
	raw, err := dir.Read(ctx, principal, maxAuthFile)
	if errors.Is(err, fs.ErrNotExist) {
		return holdRead{}
	}
	if err != nil {
		return holdRead{exists: true, unknown: true}
	}
	read := holdRead{exists: true}
	for line := range strings.FieldsSeq(string(raw)) {
		if !validObligation(line) {
			// An entry the store does not recognise may owe a stop it cannot name (I1).
			read.unknown = true
			continue
		}
		if !slices.Contains(read.turns, line) {
			read.turns = append(read.turns, line)
		}
	}
	read.unknown = read.unknown || len(read.turns) == 0
	return read
}

// union returns a followed by the elements of b that a lacks.
func union(a, b []string) []string {
	out := slices.Clone(a)
	for _, x := range b {
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

// without returns a minus the elements of b.
func without(a, b []string) []string {
	return slices.DeleteFunc(slices.Clone(a), func(x string) bool { return slices.Contains(b, x) })
}
