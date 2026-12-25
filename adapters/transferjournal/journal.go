package transferjournal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/transferv1"
)

// Entry is the journaled state of one transfer action on one item. State is the step the host reached, Fence is the
// fence of the command that reached it, and SHA256 and Size describe the archive the step concerns, when it has one.
type Entry struct {
	State  string `json:"state"`
	Fence  int64  `json:"fence"`
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
}

// locksDir is the folder of the lock files under the journal directory.
const locksDir = "locks"

// lockRetry is how often a waiting operation polls a lock that another process holds.
const lockRetry = 50 * time.Millisecond

// Journal stores one file per transfer, item and action under its directory and serializes the operations of each
// session item. It is safe for concurrent use by one process; the file locks also exclude a second process that
// shares the directory, for example a host worker that restarts while its predecessor still runs.
type Journal struct {
	dir  string
	mu   sync.Mutex
	keys map[string]chan struct{}
	// syncFolder makes the entries of a folder durable. It is syncDir; a test replaces it to fail one sync.
	syncFolder func(dir string) error
}

// Open creates the journal directory dir, with mode 0700, and returns the journal in it. dir must be absolute.
func Open(dir string) (*Journal, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("transfer journal directory must be absolute")
	}
	j := &Journal{dir: dir, keys: map[string]chan struct{}{}, syncFolder: syncDir}
	if err := ensureDir(string(filepath.Separator), filepath.Join(dir, locksDir), j.syncFolder); err != nil {
		return nil, fmt.Errorf("create transfer journal: %w", err)
	}
	return j, nil
}

// Get returns the entry of action on the item of transfer, and false when none was written. transfer is a UUID, item
// is the 64-character hex id of the item, and action is one of export, import, remove_source or remove_target.
func (j *Journal) Get(ctx context.Context, transfer, item, action string) (Entry, bool, error) {
	if err := ctx.Err(); err != nil {
		return Entry{}, false, err
	}
	path, err := j.path(transfer, item, action)
	if err != nil {
		return Entry{}, false, err
	}
	raw, err := os.ReadFile(path) //nolint:gosec // the path is built from validated identifiers under the journal directory
	if errors.Is(err, fs.ErrNotExist) {
		return Entry{}, false, nil
	}
	if err != nil {
		return Entry{}, false, fmt.Errorf("read transfer journal: %w", err)
	}
	var e Entry
	if err := json.Unmarshal(raw, &e); err != nil {
		return Entry{}, false, fmt.Errorf("decode transfer journal: %w", err)
	}
	return e, true, nil
}

// Put replaces the entry of action on the item of transfer. The write is synced before Put returns, so an entry
// written before an effect survives a crash that follows it.
func (j *Journal) Put(ctx context.Context, transfer, item, action string, e Entry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := j.path(transfer, item, action)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode transfer journal: %w", err)
	}
	dir := filepath.Dir(path)
	if err := ensureDir(j.dir, dir, j.syncFolder); err != nil {
		return fmt.Errorf("create transfer journal folder: %w", err)
	}
	return writeDurable(dir, filepath.Base(path), raw)
}

// Lock waits until no other operation runs on the session item of kind and ref, and then holds it until the returned
// function is called. kind is "binding" or "work_session" and ref is the item's reference. The wait ends when ctx is
// done, and the error is then ctx.Err(). The returned function must be called exactly once.
func (j *Journal) Lock(ctx context.Context, kind, ref string) (func(), error) {
	sum := sha256.Sum256([]byte(kind + "\x00" + ref))
	key := hex.EncodeToString(sum[:])
	sem := j.semaphore(key)
	select {
	case sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	f, err := os.OpenFile(filepath.Join(j.dir, locksDir, key+".lock"), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // the lock name is a hash under the journal directory
	if err != nil {
		<-sem
		return nil, fmt.Errorf("open transfer lock: %w", err)
	}
	fd := int(f.Fd())
	for {
		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			_ = f.Close()
			<-sem
			return nil, fmt.Errorf("lock transfer item: %w", err)
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			<-sem
			return nil, ctx.Err()
		case <-time.After(lockRetry):
		}
	}
	return func() {
		_ = syscall.Flock(fd, syscall.LOCK_UN)
		_ = f.Close()
		<-sem
	}, nil
}

// semaphore returns the in-process gate of one item key, created on first use.
func (j *Journal) semaphore(key string) chan struct{} {
	j.mu.Lock()
	defer j.mu.Unlock()
	sem, ok := j.keys[key]
	if !ok {
		sem = make(chan struct{}, 1)
		j.keys[key] = sem
	}
	return sem
}

// path returns the file of one entry after checking that every identifier has its exact shape.
func (j *Journal) path(transfer, item, action string) (string, error) {
	if uuid.Validate(transfer) != nil || !transferv1.ValidItemID(item) {
		return "", errors.New("transfer journal key is invalid")
	}
	switch action {
	case "export", "import", "remove_source", "remove_target":
	default:
		return "", errors.New("transfer journal action is invalid")
	}
	return filepath.Join(j.dir, transfer, item, action+".json"), nil
}

// writeDurable replaces name in dir with raw: the bytes go to a temporary file that is synced and renamed over the
// name, and then the folder is synced. A failure leaves the previous content in place.
func writeDurable(dir, name string, raw []byte) error {
	f, err := os.CreateTemp(dir, name+".*.tmp")
	if err != nil {
		return fmt.Errorf("create transfer journal file: %w", err)
	}
	tmp := f.Name()
	_, werr := f.Write(raw)
	serr := f.Sync()
	cerr := f.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("write transfer journal: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("place transfer journal file: %w", err)
	}
	return syncDir(dir)
}

// ensureDir creates dir and each missing folder between base and dir, with mode 0700, one level at a time from the top.
// base must exist and contain dir. The parent of every level is synced with sync on every call, not only when this call
// created the level: a folder that an earlier call created and whose parent sync failed is synced again before any entry
// is written beneath it.
func ensureDir(base, dir string, syncFolder func(string) error) error {
	rel, err := filepath.Rel(base, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("transfer journal folder lies outside its base")
	}
	if rel == "." {
		return nil
	}
	cur := base
	for part := range strings.SplitSeq(rel, string(filepath.Separator)) {
		next := filepath.Join(cur, part)
		if _, err := os.Stat(next); err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			if err := os.Mkdir(next, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
		}
		if err := syncFolder(cur); err != nil {
			return err
		}
		cur = next
	}
	return nil
}

// syncDir makes the entries of dir durable.
func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // the journal folder of this host
	if err != nil {
		return fmt.Errorf("open transfer journal folder: %w", err)
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return fmt.Errorf("sync transfer journal folder: %w", err)
	}
	return d.Close()
}
