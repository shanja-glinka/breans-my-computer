package worksqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	// The driver registers the "sqlite3" database/sql driver, and the embed package
	// carries the SQLite WebAssembly build that the driver runs.
	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/embed"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

const (
	// lockFileName is the advisory lock that makes one process the owner of the data directory.
	lockFileName = "workcore.lock"
	// dbFileName is the SQLite database with the states, journal, receipts and outbox.
	dbFileName = "work.db"
	// driverName is the database/sql driver name the ncruces driver registers.
	driverName = "sqlite3"
)

// ErrInsecureDir reports a data directory or database file that other users can read or write.
var ErrInsecureDir = errors.New("work data is accessible to other users")

// Store is the SQLite implementation of [workstate.Store] and [workstate.Outbox].
// It owns its data directory from [Open] until [Store.Close] and is safe for
// concurrent use by the goroutines of its process.
type Store struct {
	db        *sql.DB
	lock      *os.File
	clock     ports.Clock
	closeOnce sync.Once
	closeErr  error
	// subMu guards journal subscribers and the run watch signal.
	subMu      sync.Mutex
	subs       []chan struct{}
	pushSubs   []chan struct{}
	runChanges chan struct{}
}

var (
	_ workstate.Store   = (*Store)(nil)
	_ workstate.Outbox  = (*Store)(nil)
	_ workstate.Catalog = (*Store)(nil)
)

// Open creates the data directory with mode 0700 when it is missing, takes the
// advisory lock of the directory and opens the database in it, applying the
// migrations that are not applied yet. It returns [workstate.ErrLocked] when another
// process owns the directory, [ErrInsecureDir] when the directory or the database
// is accessible to other users, and it reads the receipt times from clock.
func Open(ctx context.Context, dir string, clock ports.Clock) (*Store, error) {
	if clock == nil {
		return nil, errors.New("worksqlite: clock is nil")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve work data directory: %w", err)
	}
	if err := prepareDir(abs); err != nil {
		return nil, err
	}
	lock, err := acquireLock(filepath.Join(abs, lockFileName))
	if err != nil {
		return nil, err
	}
	db, err := openDatabase(ctx, filepath.Join(abs, dbFileName))
	if err != nil {
		return nil, errors.Join(err, unlockAndClose(lock))
	}
	return &Store{db: db, lock: lock, clock: clock}, nil
}

// Close closes the database and releases the directory lock. Calls after the first
// one return the result of the first call.
func (s *Store) Close() error {
	s.closeOnce.Do(func() {
		s.closeErr = errors.Join(s.db.Close(), unlockAndClose(s.lock))
	})
	return s.closeErr
}

// prepareDir creates dir with mode 0700 when it is missing and refuses an existing
// directory that grants any permission to group or other users.
func prepareDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create work data directory: %w", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("inspect work data directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("worksqlite: work data path %s is not a directory", dir)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%w: %s has mode %o", ErrInsecureDir, dir, perm)
	}
	return nil
}

// acquireLock opens the lock file and takes an exclusive, non-blocking flock on it.
// The file stays open for as long as the store lives, because the lock belongs to
// the open file description.
func acquireLock(path string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Clean(path), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open work lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		closeErr := f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.Join(workstate.ErrLocked, closeErr)
		}
		return nil, errors.Join(fmt.Errorf("lock work store: %w", err), closeErr)
	}
	return f, nil
}

// unlockAndClose releases the flock of f and closes the file.
func unlockAndClose(f *os.File) error {
	unlockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return errors.Join(unlockErr, f.Close())
}

// createDatabaseFile makes sure the database file exists with mode 0600 and refuses
// a file that other users can read or write.
func createDatabaseFile(path string) error {
	f, err := os.OpenFile(filepath.Clean(path), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("open work database file: %w", err)
	}
	info, statErr := f.Stat()
	closeErr := f.Close()
	if statErr != nil {
		return errors.Join(fmt.Errorf("inspect work database file: %w", statErr), closeErr)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return errors.Join(fmt.Errorf("%w: %s has mode %o", ErrInsecureDir, path, perm), closeErr)
	}
	return closeErr
}

// openDatabase opens the database at path and migrates it to the current schema.
func openDatabase(ctx context.Context, path string) (*sql.DB, error) {
	if err := createDatabaseFile(path); err != nil {
		return nil, err
	}
	db, err := sql.Open(driverName, dataSourceName(path))
	if err != nil {
		return nil, fmt.Errorf("open work database: %w", err)
	}
	// One connection serializes the uses of the file inside this process, and every
	// write transaction starts with BEGIN IMMEDIATE, so another connection waits too.
	db.SetMaxOpenConns(1)
	if err := migrate(ctx, db, path); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return db, nil
}

// dataSourceName returns the driver data source for the database at path. Every new
// connection runs the PRAGMAs in order: a busy timeout first, then WAL, full
// synchronous writes and foreign keys. Transactions default to BEGIN IMMEDIATE.
func dataSourceName(path string) string {
	query := url.Values{}
	query.Set("_txlock", "immediate")
	query.Add("_pragma", "busy_timeout(5000)")
	query.Add("_pragma", "journal_mode(wal)")
	query.Add("_pragma", "synchronous(full)")
	query.Add("_pragma", "foreign_keys(1)")
	return (&url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}).String()
}

// rollbackAfter rolls tx back and returns cause, joined with the rollback error when
// the rollback fails too.
func rollbackAfter(tx *sql.Tx, cause error) error {
	if err := tx.Rollback(); err != nil {
		return errors.Join(cause, fmt.Errorf("roll back work transaction: %w", err))
	}
	return cause
}
