package worksqlite

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
)

// migrationFiles holds the schema steps. The file at index i moves the database to
// user_version i+1, so a shipped step is never renamed or reordered.
//
//go:embed migrations/*.sql
var migrationFiles embed.FS

// migrationDir is the directory of migrationFiles.
const migrationDir = "migrations"

// migrate applies every migration newer than the user_version of the database, each
// in its own immediate transaction, and refuses a database that a newer build wrote. A database that exists and has a
// step to take is copied to dbPath+".v<version>.bak" first (K106): a local migration is never undone and a build that
// predates it refuses the new file, so the copy is how the owner returns to the old build. The copy is kept for the
// owner to delete. dbPath is empty for a database that has no file, which has nothing to copy.
func migrate(ctx context.Context, db *sql.DB, dbPath string) error {
	entries, err := fs.ReadDir(migrationFiles, migrationDir)
	if err != nil {
		return fmt.Errorf("read work schema: %w", err)
	}
	current, err := userVersion(ctx, db)
	if err != nil {
		return err
	}
	if current > len(entries) {
		return fmt.Errorf("worksqlite: database schema version %d is newer than this build (%d)", current, len(entries))
	}
	if current > 0 && current < len(entries) && dbPath != "" {
		if err := backupDatabase(ctx, db, dbPath, current); err != nil {
			return err
		}
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = path.Join(migrationDir, entry.Name())
	}
	for current < len(names) {
		next := current + 1
		if next == projectPathsVersion || next == itemRetryVersion {
			// What these steps fill in from the stored works reads them as this build does, with the columns of every later step: all of them are one
			// transaction with it, so the database never stands at a version that was not filled in.
			next = len(names)
		}
		if err := applyMigrations(ctx, db, names[current:next], current+1); err != nil {
			return err
		}
		current = next
	}
	return nil
}

// projectPathsVersion is the step that adds the reservations of project paths, which are filled from the stored works (backfillProjectPaths).
const projectPathsVersion = 74

// itemRetryVersion is the step that adds the retry of a failed task; the tasks that failed before it are told to Core (tellRetryableTasks).
const itemRetryVersion = 75

// userVersion reads the schema version stored in the database header.
func userVersion(ctx context.Context, q querier) (int, error) {
	var version int
	if err := q.QueryRowContext(ctx, userVersionSQL).Scan(&version); err != nil {
		return 0, fmt.Errorf("read work schema version: %w", err)
	}
	return version, nil
}

// applyMigrations runs the steps names, the first of which leads to version, in one transaction, and checks the schema version each step leaves.
// What a step fills in from the stored works (the reservations of project paths, the retry answers) is written at the end of the transaction of the step.
func applyMigrations(ctx context.Context, db *sql.DB, names []string, version int) error {
	last := names[len(names)-1]
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return fmt.Errorf("begin work migration %s: %w", names[0], err)
	}
	paths, retry := false, false
	for i, name := range names {
		body, err := fs.ReadFile(migrationFiles, name)
		if err != nil {
			return rollbackAfter(tx, fmt.Errorf("read work migration %s: %w", name, err))
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			return rollbackAfter(tx, fmt.Errorf("apply work migration %s: %w", name, err))
		}
		after, err := userVersion(ctx, tx)
		if err != nil {
			return rollbackAfter(tx, err)
		}
		if after != version+i {
			return rollbackAfter(tx, fmt.Errorf("worksqlite: migration %s left schema version %d, want %d", name, after, version+i))
		}
		paths, retry = paths || after == projectPathsVersion, retry || after == itemRetryVersion
	}
	if paths {
		if err := backfillProjectPaths(ctx, tx); err != nil {
			return rollbackAfter(tx, fmt.Errorf("backfill project path reservations: %w", err))
		}
	}
	if retry {
		if err := tellRetryableTasks(ctx, tx); err != nil {
			return rollbackAfter(tx, fmt.Errorf("tell which failed tasks may start again: %w", err))
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit work migration %s: %w", last, err)
	}
	return nil
}

// backupDatabase makes sure a complete copy of the database at dbPath+".v<version>.bak" exists before a migration changes
// the file. The copy is written to a temporary file next to it, flushed, checked and only then renamed, so the final name
// never holds a partial copy. A copy that is already there must be one: it opens as a database of this very version, or the
// migration stops with an error and the file is neither used nor replaced (F2). The write-ahead log is folded into the file
// first, so the copy alone is the database at that version. A copy that is complete is kept as it is, the oldest state of
// that version.
func backupDatabase(ctx context.Context, db *sql.DB, dbPath string, version int) error {
	dst := fmt.Sprintf("%s.v%d.bak", dbPath, version)
	if _, err := os.Stat(dst); err == nil {
		if err := checkBackup(ctx, dst, version); err != nil {
			return fmt.Errorf("worksqlite: the database copy %s is not usable, move it away before the next start: %w", dst, err)
		}
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("inspect work database copy %s: %w", dst, err)
	}
	if _, err := db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return fmt.Errorf("fold the work database log before its copy: %w", err)
	}
	tmp := dst + ".tmp"
	if err := copyFileSynced(dbPath, tmp); err != nil {
		return err
	}
	if err := checkBackup(ctx, tmp, version); err != nil {
		return fmt.Errorf("worksqlite: the new copy of the work database is not usable: %w", err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		return fmt.Errorf("publish work database copy %s: %w", dst, err)
	}
	return syncDir(filepath.Dir(dst))
}

// copyFileSynced writes src to dst with mode 0600, replacing an unfinished temporary file of an earlier try, and flushes it
// before it returns.
func copyFileSynced(src, dst string) (err error) {
	in, err := os.Open(filepath.Clean(src))
	if err != nil {
		return fmt.Errorf("open work database for its copy: %w", err)
	}
	defer func() { err = errors.Join(err, in.Close()) }()
	out, err := os.OpenFile(filepath.Clean(dst), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create work database copy %s: %w", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		return errors.Join(fmt.Errorf("copy work database to %s: %w", dst, err), out.Close())
	}
	if err := out.Sync(); err != nil {
		return errors.Join(fmt.Errorf("flush work database copy %s: %w", dst, err), out.Close())
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("close work database copy %s: %w", dst, err)
	}
	return nil
}

// checkBackup opens the file read-only as a SQLite database and requires the schema version it was copied at and a clean
// quick check, so a truncated or foreign file is not taken for a copy.
func checkBackup(ctx context.Context, file string, version int) error {
	db, err := sql.Open(driverName, "file:"+file+"?mode=ro")
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}
	defer func() { _ = db.Close() }()
	got, err := userVersion(ctx, db)
	if err != nil {
		return err
	}
	if got != version {
		return fmt.Errorf("schema version %d, want %d", got, version)
	}
	var verdict string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&verdict); err != nil {
		return fmt.Errorf("quick check: %w", err)
	}
	if verdict != "ok" {
		return fmt.Errorf("quick check: %s", verdict)
	}
	return nil
}

// syncDir flushes the directory entry of a renamed file.
func syncDir(dir string) error {
	d, err := os.Open(filepath.Clean(dir))
	if err != nil {
		return fmt.Errorf("open directory %s: %w", dir, err)
	}
	syncErr := d.Sync()
	return errors.Join(syncErr, d.Close())
}
