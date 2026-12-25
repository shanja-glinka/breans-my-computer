//go:build darwin || linux

package hostfiles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const (
	attachmentsDir     = "attachments"
	attachmentsDirMode = 0o700
	copyMode           = 0o400 // not a protection (the agent owns its session); the mode only marks the copy as not meant to be edited
)

// TurnBudget is the byte budget of the copies one turn holds in its session, and the record of which copies they are,
// by how recently they were opened.
type TurnBudget struct {
	mu     sync.Mutex
	limit  int64
	used   int64
	seq    uint64
	copies map[string]*copyRecord
}

type copyRecord struct {
	size   int64
	opened uint64
}

// NewTurnBudget returns an empty budget of limit bytes.
func NewTurnBudget(limit int64) *TurnBudget {
	return &TurnBudget{limit: limit, copies: make(map[string]*copyRecord)}
}

// Used is the byte count of the copies the budget holds.
func (b *TurnBudget) Used() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

// openAttachments opens the attachments directory of a session without following a link. With create it makes the
// directory when it is absent. A symlink or a non-directory there is refused and left alone: it is never followed and
// never repaired by deleting anything.
func openAttachments(session *Root, create bool) (int, error) {
	fd, err := openat(session.fd, attachmentsDir, dirFlags, 0)
	if errors.Is(err, unix.ENOENT) && create {
		if merr := unix.Mkdirat(session.fd, attachmentsDir, attachmentsDirMode); merr != nil && !errors.Is(merr, unix.EEXIST) {
			return -1, fmt.Errorf("hostfiles: create the attachments directory: %w", merr)
		}
		fd, err = openat(session.fd, attachmentsDir, dirFlags, 0)
	}
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return -1, refuse(ReasonNotFound, "the session has no attachments directory")
		}
		if cerr := classify(session.fd, attachmentsDir, attachmentsDir, err); cerr != nil {
			if reason, ok := ReasonOf(cerr); ok && (reason == ReasonSymlinkInPath || reason == ReasonNotRegularFile) {
				return -1, refuse(ReasonUnsafeDestination, "the attachments entry of the session is not a plain directory")
			}
			return -1, cerr
		}
	}
	session.step("attachments")
	return fd, nil
}

// Materialize writes an independent COPY of the stored file id into the session as attachments/<id>-<safe name>:
// everything relative to the pinned session descriptor, the attachments directory opened (or made) without following a
// link, an exclusive temporary file inside it, then an atomic rename over any older copy of the same
// name (copies are disposable). The temporary file is created with its final mode and gets no metadata write afterwards.
// After the publication the call checks on descriptors that the published name is the file it wrote (same device and
// inode, a regular file, one link) and that the directory it held is still the session's attachments entry; otherwise it
// returns ReasonMaterializationTampered, counts nothing in the budget and reports no path (an agent can defeat its own
// materialization, and the host then lists no copy). The copy is never a hard link, so nothing the agent does to it
// reaches the canonical bytes. A file larger than the whole budget is refused with ReasonBudget. When the copy does not fit the room left,
// evict false refuses it likewise (the start of a turn: the rest is "available by id"); evict true first evicts the
// least recently opened copies of this turn (the request of an agent).
func (s *Store) Materialize(ctx context.Context, session *Root, b *TurnBudget, id, name string, evict bool) (Copy, error) {
	if err := checkID(id); err != nil {
		return Copy{}, err
	}
	if err := ctx.Err(); err != nil {
		return Copy{}, err
	}
	copyName := id + "-" + SafeName(name)
	unlock := s.locks.lock(id)
	src, err := s.openStored(id)
	unlock()
	if err != nil {
		return Copy{}, err
	}
	defer src.Close() //nolint:errcheck // read only
	info, err := src.Stat()
	if err != nil {
		return Copy{}, err
	}
	size := info.Size()
	if size > b.limit {
		return Copy{}, refuse(ReasonBudget, "the file (%d bytes) is larger than the whole budget of the turn (%d bytes)", size, b.limit)
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	replaced := int64(0)
	if old := b.copies[copyName]; old != nil {
		replaced = old.size
	}
	if over := b.used - replaced + size - b.limit; over > 0 {
		if !evict {
			return Copy{}, refuse(ReasonBudget, "no room left in the budget of the turn")
		}
		_, soft, hard := s.evictLocked(session, b, over, copyName)
		if hard != nil {
			return Copy{}, hard
		}
		// A copy that could not be removed still holds its bytes in the budget; the removal error is accounted for here,
		// before anything new is written.
		if b.used-replaced+size > b.limit {
			e := newRefusal(ReasonBudget, "no room left in the budget of the turn")
			if soft != nil {
				e.Detail += ": a copy of this turn could not be removed"
				e.Internal = soft.Error()
			}
			return Copy{}, e
		}
	}

	dir, err := openAttachments(session, true)
	if err != nil {
		return Copy{}, err
	}
	defer unix.Close(dir) //nolint:errcheck // the directory descriptor is only read through
	tmp, written, err := writeCopy(ctx, dir, src, size, session)
	if err != nil {
		return Copy{}, err
	}
	// The written file stays open until the publication is verified: while a descriptor holds the inode, the filesystem
	// cannot hand it to a file the agent plants after deleting ours, so a matching device and inode proves the very file.
	defer written.Close() //nolint:errcheck // the data is written; the copy is disposable
	session.step("written")
	if err := unix.Renameat(dir, tmp, dir, copyName); err != nil {
		_ = unlinkat(dir, tmp)
		switch {
		case errors.Is(err, unix.ENOENT):
			return Copy{}, refuse(ReasonMaterializationTampered, "the temporary file of the copy was moved away")
		case errors.Is(err, unix.EISDIR) || errors.Is(err, unix.ENOTEMPTY):
			return Copy{}, refuse(ReasonUnsafeDestination, "a directory stands where the copy goes")
		}
		return Copy{}, fmt.Errorf("hostfiles: publish the copy: %w", err)
	}
	session.step("published")
	// The rename replaced whatever copy of this name there was.
	if replaced > 0 {
		b.used -= replaced
		delete(b.copies, copyName)
	}
	if s.beforeVerify != nil {
		s.beforeVerify(written)
	}
	if err := verifyCopy(session, dir, copyName, written, size); err != nil {
		_ = unlinkat(dir, copyName)
		return Copy{}, err
	}
	b.seq++
	b.used += size
	b.copies[copyName] = &copyRecord{size: size, opened: b.seq}
	s.touch(id, time.Now())
	return Copy{RelPath: attachmentsDir + "/" + copyName, Name: copyName, Size: size}, nil
}

// verifyCopy checks, on descriptors, that what stands under the published name is the file this call wrote and that the
// directory it was published into is still the session's attachments entry. The agent can move a temporary file or the
// directory itself, or plant a hard link or a FIFO under the temporary name, between the steps; such a copy is not the one
// the host wrote, so it is not reported (the agent can only move things where it may already write, and the bytes are
// ones it may already read, so the harm is bounded; what the host must not do is claim the copy is there).
func verifyCopy(session *Root, dir int, name string, written *os.File, size int64) error {
	tampered := func(what string) error { return refuse(ReasonMaterializationTampered, "%s", what) }
	fd, err := openat(dir, name, readFlags, 0)
	if err != nil {
		return tampered("the copy is not where it was published")
	}
	st, err := fstat(fd)
	_ = unix.Close(fd)
	live, lerr := fstat(int(written.Fd())) // the live descriptor of the file this call wrote
	if err != nil || lerr != nil || !isRegular(&st) || linkCount(&st) != 1 || !sameInode(&st, &live) || st.Size != size {
		return tampered("the published name is not the file that was written")
	}
	held, err := fstat(dir)
	if err != nil {
		return err
	}
	entry, err := fstatat(session.fd, attachmentsDir)
	if err != nil || !sameInode(&entry, &held) {
		return tampered("the attachments directory is no longer the one in the session")
	}
	return nil
}

func sameInode(a, b *unix.Stat_t) bool { return uint64(a.Dev) == uint64(b.Dev) && a.Ino == b.Ino } //nolint:gosec // identity comparison

// writeCopy creates the temporary file in the attachments directory with its final mode (no metadata is written to it
// afterwards: once the agent could have moved the file, a chmod would land on whatever inode it moved), copies exactly size
// bytes of src into it and returns the temporary name and the file, still open: the caller verifies the publication against
// that live descriptor. The file is gone on failure.
func writeCopy(ctx context.Context, dir int, src io.Reader, size int64, session *Root) (string, *os.File, error) {
	name := tempPrefix + randomHex()
	fd, err := openat(dir, name, createFlags, copyMode)
	if err != nil {
		return "", nil, fmt.Errorf("hostfiles: create a copy: %w", err)
	}
	f, err := file(fd, name)
	if err != nil {
		_ = unlinkat(dir, name)
		return "", nil, err
	}
	session.step("temp")
	fail := func(err error) (string, *os.File, error) {
		_ = f.Close()
		_ = unlinkat(dir, name)
		return "", nil, err
	}
	buf := make([]byte, copyBuf)
	var written int64
	for written < size {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		want := min(int64(len(buf)), size-written)
		n, rerr := src.Read(buf[:want])
		if n > 0 {
			if _, err := f.Write(buf[:n]); err != nil {
				return fail(fmt.Errorf("hostfiles: write the copy: %w", err))
			}
			written += int64(n)
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) && written == size {
				break
			}
			return fail(fmt.Errorf("hostfiles: read the stored file: %w", rerr))
		}
	}
	return name, f, nil
}

// Evict removes the least recently opened copies this turn made, until at least free bytes are freed or none are left.
// A copy that cannot be removed stays in the account and the error is returned. The removal is unlinkat relative to the pinned session descriptor and to the attachments directory opened from it
// without following a link: a symlink planted at a copy's name is unlinked itself, its target is never touched, and an
// attachments entry that is a symlink or not a directory is refused.
func (s *Store) Evict(session *Root, b *TurnBudget, free int64) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	freed, soft, hard := s.evictLocked(session, b, free, "")
	return freed, errors.Join(hard, soft)
}

// Release removes every copy this turn made.
func (s *Store) Release(session *Root, b *TurnBudget) error {
	_, err := s.Evict(session, b, math.MaxInt64)
	return err
}

// evictLocked returns the bytes freed, the errors of unlinking single copies (soft: the copy leaves the account anyway) and
// the error of reaching the attachments directory (hard). The caller holds b.mu.
func (s *Store) evictLocked(session *Root, b *TurnBudget, free int64, keep string) (freed int64, soft, hard error) {
	if free <= 0 || len(b.copies) == 0 {
		return 0, nil, nil
	}
	dir, err := openAttachments(session, false)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			// No directory: the copies are gone with it.
			var gone int64
			for n, c := range b.copies {
				if n != keep {
					gone += c.size
					delete(b.copies, n)
				}
			}
			b.used -= gone
			return gone, nil, nil
		}
		return 0, nil, err
	}
	defer unix.Close(dir) //nolint:errcheck // the directory descriptor is only read through
	names := make([]string, 0, len(b.copies))
	for n := range b.copies {
		if n != keep {
			names = append(names, n)
		}
	}
	sort.Slice(names, func(i, j int) bool { return b.copies[names[i]].opened < b.copies[names[j]].opened })
	var errs []error
	for _, n := range names {
		if freed >= free {
			break
		}
		c := b.copies[n]
		if err := unlinkat(dir, n); err != nil && !errors.Is(err, unix.ENOENT) {
			// Not removed (the agent made the directory unwritable, or put a directory at the name): the bytes stay in the
			// account, because they are still on disk.
			errs = append(errs, fmt.Errorf("hostfiles: evict %q: %w", n, err))
			continue
		}
		freed += c.size
		b.used -= c.size
		delete(b.copies, n)
	}
	return freed, errors.Join(errs...), nil
}
