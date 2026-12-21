//go:build darwin || linux

package hostfiles

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const (
	tempPrefix = ".tmp-"
	lockName   = ".lock"
	syncedName = ".synced"
	storeMode  = 0o700
	fileMode   = 0o600
	copyBuf    = 64 << 10
)

// Store is the canonical file store, keyed by file id. Every operation runs relative to the directory descriptor pinned
// when the store was opened. A Store owns its directory exclusively (an flock on a lock file held for the Store's life), so
// the in-process id locks and the byte accounting are the only synchronization the directory needs.
type Store struct {
	cfg    Config
	fd     int
	lockFD int
	locks  idLocks

	// mu guards the accounting and the set of active temporary files. The accounting is changed only by the step that
	// changes a file (publish, remove) and is never assigned from a listing, so a listing that is older than a parallel Put
	// or Remove cannot overwrite it.
	mu       sync.Mutex
	used     int64 // published bytes
	pending  int64 // bytes counted against the limit for files not yet published
	lastUsed map[string]time.Time
	active   map[string]struct{} // temporary files of a Put in progress: the sweeper never touches them

	// Test hooks; nil in production.
	afterStage    func()
	beforePublish func(id string)
	afterList     func()
	publishFn     func(dirfd int, from, to string) publishOutcome
	tempNameFn    func() string
	beforeVerify  func(written *os.File)
	syncDirFn     func(fd int) error
}

type openHooks struct {
	syncPath func(path string) error
}

// OpenStore opens (and creates, 0700) the store directory, pins it and takes its exclusive ownership: a second Store on the
// same directory, in this process or another, is refused with ReasonStoreInUse. The directory itself is admin-owned; a
// symlink at its path is refused. A directory the call creates is made durable together with the parents it created.
func OpenStore(cfg Config) (*Store, error) { return openStore(cfg, openHooks{}) }

func openStore(cfg Config, h openHooks) (*Store, error) {
	if !filepath.IsAbs(cfg.Dir) {
		return nil, fmt.Errorf("hostfiles: the store directory must be absolute")
	}
	// The accepted minimums are floors: a setting can keep a file longer, never shorter.
	cfg.TempMaxAge = max(cfg.TempMaxAge, DefaultTempMaxAge)
	cfg.OrphanMaxAge = max(cfg.OrphanMaxAge, DefaultOrphanMaxAge)
	if h.syncPath == nil {
		h.syncPath = syncPath
	}
	if err := os.MkdirAll(cfg.Dir, storeMode); err != nil {
		return nil, fmt.Errorf("hostfiles: create the store: %w", err)
	}
	fd, err := openat(unix.AT_FDCWD, cfg.Dir, dirFlags, 0)
	if err != nil {
		return nil, fmt.Errorf("hostfiles: open the store: %w", err)
	}
	lockFD, err := openat(fd, lockName, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, fileMode)
	if err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("hostfiles: open the store lock: %w", err)
	}
	if err := flockNB(lockFD); err != nil {
		_ = unix.Close(lockFD)
		_ = unix.Close(fd)
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, refuse(ReasonStoreInUse, "the store directory is owned by another store")
		}
		return nil, fmt.Errorf("hostfiles: lock the store: %w", err)
	}
	s := &Store{cfg: cfg, fd: fd, lockFD: lockFD, lastUsed: make(map[string]time.Time), active: make(map[string]struct{})}
	if err := s.ensureDurable(h.syncPath); err != nil {
		_ = s.Close()
		return nil, err
	}
	entries, err := s.list()
	if err != nil {
		_ = s.Close()
		return nil, err
	}
	for _, e := range entries {
		s.used += e.size
	}
	return s, nil
}

func flockNB(fd int) error {
	for {
		err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

// ensureDurable makes the store directory and every parent above it durable, once. It runs on every OpenStore until a marker
// written AFTER all the syncs succeeded is found in the store directory: an open that created the directories and then failed
// to sync a parent leaves no marker, so the next open syncs the chain again instead of trusting that the directory exists. No
// parent is skipped: one that cannot be opened for the sync (no read permission) fails the open too, because a missing
// permission proves nothing about durability; the store then belongs in a directory whose parents the host may read.
func (s *Store) ensureDurable(syncOne func(string) error) error {
	if st, err := fstatat(s.fd, syncedName); err == nil && isRegular(&st) {
		return nil
	}
	for p := s.cfg.Dir; ; p = filepath.Dir(p) {
		if err := syncOne(p); err != nil {
			return fmt.Errorf("hostfiles: make the store directory durable: %w", err)
		}
		if filepath.Dir(p) == p {
			break
		}
	}
	fd, err := openat(s.fd, syncedName, unix.O_WRONLY|unix.O_CREAT|unix.O_TRUNC|unix.O_NOFOLLOW|unix.O_CLOEXEC, fileMode)
	if err != nil {
		return fmt.Errorf("hostfiles: write the durability marker: %w", err)
	}
	f, err := file(fd, syncedName)
	if err != nil {
		return err
	}
	err = errors.Join(f.Sync(), f.Close())
	if err == nil {
		err = s.syncDir()
	}
	if err != nil {
		return fmt.Errorf("hostfiles: write the durability marker: %w", err)
	}
	return nil
}

// syncPath fsyncs the directory at path. Parents are opened following links: a parent may be a symlinked path component
// (/tmp), which is the host's own, and only the fsync of whatever directory it names matters.
func syncPath(path string) error {
	fd, err := openat(unix.AT_FDCWD, path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd) //nolint:errcheck // synced above
	return syncDir(fd)
}

func (s *Store) syncDir() error {
	if s.syncDirFn != nil {
		return s.syncDirFn(s.fd)
	}
	return syncDir(s.fd)
}

// Close releases the pinned directory and the ownership of it.
func (s *Store) Close() error {
	return errors.Join(unix.Close(s.lockFD), unix.Close(s.fd))
}

// scanEntry is one published file met by a listing.
type scanEntry struct {
	id    string
	size  int64
	mtime time.Time
}

// names lists the entries of the store directory through a fresh open of it, so a second listing starts from the top.
func (s *Store) names() ([]string, error) {
	fd, err := openat(s.fd, ".", dirFlags, 0)
	if err != nil {
		return nil, err
	}
	d := os.NewFile(uintptr(fd), "store")
	defer d.Close() //nolint:errcheck // read only
	return d.Readdirnames(-1)
}

// list is a snapshot of the published files. It changes no accounting: a snapshot is older than the next Put or Remove.
func (s *Store) list() ([]scanEntry, error) {
	names, err := s.names()
	if err != nil {
		return nil, fmt.Errorf("hostfiles: list the store: %w", err)
	}
	var out []scanEntry
	for _, n := range names {
		if !ValidID(n) {
			continue
		}
		st, err := fstatat(s.fd, n)
		if err != nil || !isRegular(&st) {
			continue
		}
		out = append(out, scanEntry{id: n, size: st.Size, mtime: mtime(&st)})
	}
	if s.afterList != nil {
		s.afterList()
	}
	return out, nil
}

// Used is the byte count of the published files.
func (s *Store) Used() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.used
}

// NeedsRoom reports whether a file of n more bytes would be refused with ReasonStoreFull now: the caller frees what it may (Sweep)
// before it puts the file, because a refused put has already read its bytes.
func (s *Store) NeedsRoom(n int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.MaxTotalBytes > 0 && s.used+s.pending+n > s.cfg.MaxTotalBytes
}

func (s *Store) touch(id string, now time.Time) {
	s.mu.Lock()
	s.lastUsed[id] = now
	s.mu.Unlock()
}

// has reports whether a regular file is published under id.
func (s *Store) has(id string) bool {
	st, err := fstatat(s.fd, id)
	return err == nil && isRegular(&st)
}

// reserve counts n more bytes of a file in the making against the byte limit.
func (s *Store) reserve(n int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg.MaxTotalBytes > 0 && s.used+s.pending+n > s.cfg.MaxTotalBytes {
		e := newRefusal(ReasonStoreFull, "the store holds %d of %d bytes", s.used+s.pending, s.cfg.MaxTotalBytes)
		e.Needed = n
		return e
	}
	s.pending += n
	return nil
}

func (s *Store) unreserve(n int64) {
	s.mu.Lock()
	s.pending -= n
	s.mu.Unlock()
}

// staged is a complete temporary file waiting for publication. It keeps its descriptor so that the publication time and the
// final fsync are applied to the very file that is renamed.
type staged struct {
	name     string
	f        *os.File
	size     int64
	reserved int64 // bytes counted against the limit for it, set by publish
	sum      [sha256.Size]byte
}

func (st *staged) hex() string { return hex.EncodeToString(st.sum[:]) }

// tempName returns a fresh temporary name; tests replace the generator to force a collision.
func (s *Store) tempName() string {
	if s.tempNameFn != nil {
		return s.tempNameFn()
	}
	return tempPrefix + randomHex()
}

// createTemp creates the temporary file exclusively and registers its name as active. A name that is already active, or
// already on disk, is somebody else's: it is left alone (neither unlinked nor unregistered) and another name is tried. Only
// the file this call created is ever removed by abort.
func (s *Store) createTemp() (*staged, error) {
	for range 16 {
		name := s.tempName()
		s.mu.Lock()
		_, taken := s.active[name]
		if !taken {
			s.active[name] = struct{}{}
		}
		s.mu.Unlock()
		if taken {
			continue
		}
		fd, err := openat(s.fd, name, createFlags, fileMode)
		if errors.Is(err, unix.EEXIST) {
			s.deactivate(name) // our registration only; the existing file is not ours
			continue
		}
		if err != nil {
			s.deactivate(name)
			return nil, fmt.Errorf("hostfiles: create a temporary file: %w", err)
		}
		f, err := file(fd, name)
		if err != nil {
			_ = unlinkat(s.fd, name)
			s.deactivate(name)
			return nil, err
		}
		return &staged{name: name, f: f}, nil
	}
	return nil, fmt.Errorf("hostfiles: create a temporary file: no free name")
}

// stage copies r into a new temporary file of the store: exclusive create, one pass that counts the size and hashes the
// same bytes, a refusal beyond limit. The temporary name is registered as active for as long as the file is the business of
// this call, so the sweeper leaves it alone however long the reader stalls. Nothing is counted against the store limit
// here: whether the bytes are new is decided at publication under the id lock, where a repeat of a stored id costs nothing.
func (s *Store) stage(ctx context.Context, r io.Reader, limit int64) (*staged, error) {
	st, err := s.createTemp()
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*staged, error) {
		s.abort(st)
		return nil, err
	}
	h := sha256.New()
	buf := make([]byte, copyBuf)
	for {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		n, rerr := r.Read(buf)
		if n > 0 {
			if st.size+int64(n) > limit {
				return fail(refuse(ReasonTooLarge, "the file is larger than %d bytes", limit))
			}
			chunk := buf[:n]
			h.Write(chunk)
			if _, err := st.f.Write(chunk); err != nil {
				return fail(fmt.Errorf("hostfiles: write: %w", err))
			}
			st.size += int64(n)
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return fail(fmt.Errorf("hostfiles: read the source: %w", rerr))
		}
	}
	copy(st.sum[:], h.Sum(nil))
	return st, nil
}

// randomHex is 128 random bits as hex, for temporary names; crypto/rand does not fail on the supported platforms.
func randomHex() string {
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

// abort removes a staged file that will not be published and gives its bytes back.
func (s *Store) abort(st *staged) {
	if st.f != nil {
		_ = st.f.Close()
	}
	_ = unlinkat(s.fd, st.name)
	s.unreserve(st.reserved)
	s.deactivate(st.name)
}

func (s *Store) deactivate(name string) {
	s.mu.Lock()
	delete(s.active, name)
	s.mu.Unlock()
}

func (s *Store) discard(st *staged) { s.abort(st) }

func (s *Store) publishNoReplace(from, to string) publishOutcome {
	if s.publishFn != nil {
		return s.publishFn(s.fd, from, to)
	}
	return publishNoReplace(s.fd, from, to)
}

// publish makes a staged file the stored file of id without ever replacing one. Under the id lock it stamps the
// publication time on the file, fsyncs it, renames it without replacement and fsyncs the directory. An id that already
// holds the same bytes is reused, but only after the directory is synced again: an earlier publication whose directory sync
// failed must not be reported durable by a repeat. An id that holds other bytes is a conflict.
func (s *Store) publish(id string, st *staged) (PutResult, error) {
	unlock := s.locks.lock(id)
	defer unlock()
	if s.beforePublish != nil {
		s.beforePublish(id)
	}
	exists := s.has(id)
	if !exists && st.reserved < st.size {
		if err := s.reserve(st.size - st.reserved); err != nil {
			s.abort(st)
			return PutResult{}, err
		}
		st.reserved = st.size
	}
	now := time.Now()
	if err := futimesNow(int(st.f.Fd()), now); err != nil {
		s.abort(st)
		return PutResult{}, fmt.Errorf("hostfiles: stamp the publication time: %w", err)
	}
	if err := st.f.Sync(); err != nil {
		s.abort(st)
		return PutResult{}, fmt.Errorf("hostfiles: sync: %w", err)
	}
	out := s.publishNoReplace(st.name, id)
	switch {
	case out.published:
		_ = st.f.Close()
		if out.cleanup != nil {
			// The file is published under both names; drop the temporary one now, or leave it to the sweeper.
			_ = unlinkat(s.fd, st.name)
		}
		s.deactivate(st.name)
		s.mu.Lock()
		s.pending -= st.reserved
		s.used += st.size
		s.lastUsed[id] = now
		s.mu.Unlock()
		if err := s.syncDir(); err != nil {
			// Published and counted, but the entry may not be durable; a repeat of this Put syncs again.
			return PutResult{}, fmt.Errorf("hostfiles: sync the store directory: %w", err)
		}
		return PutResult{Size: st.size, SHA256: st.hex()}, nil
	case errors.Is(out.err, unix.EEXIST):
		defer s.abort(st)
		size, sum, herr := s.hashStored(id)
		if herr != nil {
			return PutResult{}, herr
		}
		if sum != st.sum {
			return PutResult{}, refuse(ReasonIDConflict, "file %s is already stored with other bytes", id)
		}
		if err := s.syncDir(); err != nil {
			return PutResult{}, fmt.Errorf("hostfiles: sync the store directory: %w", err)
		}
		s.touch(id, now)
		return PutResult{Size: size, SHA256: st.hex(), Reused: true}, nil
	default:
		s.abort(st)
		return PutResult{}, fmt.Errorf("hostfiles: publish: %w", out.err)
	}
}

// hashStored reads the published file of id once and returns its size and digest. The caller holds the id lock.
func (s *Store) hashStored(id string) (size int64, sum [sha256.Size]byte, err error) {
	f, err := s.openStored(id)
	if err != nil {
		return 0, sum, err
	}
	defer f.Close() //nolint:errcheck // read only
	h := sha256.New()
	size, err = io.Copy(h, f)
	if err != nil {
		return 0, sum, fmt.Errorf("hostfiles: read the stored file: %w", err)
	}
	copy(sum[:], h.Sum(nil))
	return size, sum, nil
}

// openStored opens the published file of id read-only without following a link and checks it is a regular file.
func (s *Store) openStored(id string) (*os.File, error) {
	fd, err := openat(s.fd, id, readFlags, 0)
	if err != nil {
		return nil, classify(s.fd, id, "the stored file", err)
	}
	st, err := fstat(fd)
	if err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	if !isRegular(&st) {
		_ = unix.Close(fd)
		return nil, refuse(ReasonNotRegularFile, "the stored file %s is not a regular file", id)
	}
	return file(fd, id)
}

// Put stores the bytes of r under id: a temporary file in the store directory (O_EXCL, random name), one pass that counts
// and hashes the same bytes and refuses beyond limit, fsync, a no-replace publication under the id, fsync of the
// directory. An id that already holds the same bytes is reused (PutResult.Reused), even in a store at its byte limit,
// because nothing new is stored; one that holds other bytes is refused with ReasonIDConflict. A stored file is never
// overwritten. A new file in a store at its byte limit is refused with ReasonStoreFull.
func (s *Store) Put(ctx context.Context, id string, r io.Reader, limit int64) (PutResult, error) {
	if err := checkID(id); err != nil {
		return PutResult{}, err
	}
	st, err := s.stage(ctx, r, limit)
	if err != nil {
		return PutResult{}, err
	}
	return s.publish(id, st)
}

// Open opens the stored file of id for reading, for an upload or a copy. The descriptor stays valid whatever the sweeper
// does after the call.
func (s *Store) Open(id string) (*os.File, error) {
	if err := checkID(id); err != nil {
		return nil, err
	}
	unlock := s.locks.lock(id)
	defer unlock()
	f, err := s.openStored(id)
	if err != nil {
		return nil, err
	}
	s.touch(id, time.Now())
	return f, nil
}

// Stat reports the size and publication time of the stored file of id.
func (s *Store) Stat(id string) (FileInfo, error) {
	if err := checkID(id); err != nil {
		return FileInfo{}, err
	}
	unlock := s.locks.lock(id)
	defer unlock()
	st, err := fstatat(s.fd, id)
	if errors.Is(err, unix.ENOENT) {
		return FileInfo{}, refuse(ReasonNotFound, "file %s is not stored", id)
	}
	if err != nil {
		return FileInfo{}, err
	}
	if !isRegular(&st) {
		return FileInfo{}, refuse(ReasonNotRegularFile, "the stored file %s is not a regular file", id)
	}
	return FileInfo{Size: st.Size, ModTime: mtime(&st)}, nil
}

// Remove deletes the stored file of id. An absent file is not an error.
func (s *Store) Remove(id string) error {
	if err := checkID(id); err != nil {
		return err
	}
	unlock := s.locks.lock(id)
	defer unlock()
	return s.removeLocked(id)
}

// removeLocked deletes the published file of id and takes exactly the bytes it unlinked out of the accounting. The caller
// holds the id lock.
func (s *Store) removeLocked(id string) error {
	st, err := fstatat(s.fd, id)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := unlinkat(s.fd, id); err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	s.mu.Lock()
	s.used -= st.Size
	delete(s.lastUsed, id)
	s.mu.Unlock()
	return nil
}

// Capture reads the source relpath under root (OpenSource: pinned root, no link followed, export filter on every
// component, the open descriptor checked) and stores it under id in ONE pass from that descriptor, so the size and the
// digest are those of the bytes stored. A source that changed while it was read is refused with ReasonSourceChanged and
// nothing is published.
func (s *Store) Capture(ctx context.Context, root *Root, relPath, id string, f Filter, limit int64) (PutResult, error) {
	if err := checkID(id); err != nil {
		return PutResult{}, err
	}
	src, err := root.OpenSource(relPath, f, limit)
	if err != nil {
		return PutResult{}, err
	}
	defer src.Close() //nolint:errcheck // read only
	before, err := fstat(int(src.Fd()))
	if err != nil {
		return PutResult{}, err
	}
	st, err := s.stage(ctx, src, limit)
	if err != nil {
		return PutResult{}, err
	}
	if s.afterStage != nil {
		s.afterStage()
	}
	after, err := fstat(int(src.Fd()))
	if err != nil || after.Size != before.Size || !mtime(&after).Equal(mtime(&before)) || st.size != before.Size {
		s.discard(st)
		return PutResult{}, refuse(ReasonSourceChanged, "the source changed while it was read")
	}
	return s.publish(id, st)
}
