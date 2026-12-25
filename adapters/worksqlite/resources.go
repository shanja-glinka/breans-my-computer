package worksqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

var _ workstate.ResourceBook = (*Store)(nil)

// PeerFolders implements [workstate.ResourceBook]: the folders of the other works with their activity and, when the work has a record of
// a copy, the identity of its repository.
func (s *Store) PeerFolders(ctx context.Context, workID string) ([]workstate.PeerFolder, error) {
	return queryAll(ctx, s.db, selectPeerFoldersSQL, func(rows *sql.Rows) (workstate.PeerFolder, error) {
		var (
			p        workstate.PeerFolder
			active   int
			dev, ino int64
			has      int
		)
		err := rows.Scan(&p.WorkID, &p.Path, &active, &has, &dev, &ino)
		p.Active, p.HasIdentity, p.RepoDev, p.RepoIno = active != 0, has != 0, bitsOf(dev), bitsOf(ino)
		return p, err
	}, workID)
}

// ResourceWorks implements [workstate.ResourceBook].
func (s *Store) ResourceWorks(ctx context.Context) ([]string, error) {
	return queryAll(ctx, s.db, selectResourceWorksSQL, func(rows *sql.Rows) (string, error) {
		var id string
		err := rows.Scan(&id)
		return id, err
	})
}

// ShellReserves implements [workstate.ResourceBook].
func (s *Store) ShellReserves(ctx context.Context, workID string) ([]workstate.ShellReserve, error) {
	return queryAll(ctx, s.db, selectShellReservesSQL, func(rows *sql.Rows) (workstate.ShellReserve, error) {
		var r workstate.ShellReserve
		err := rows.Scan(&r.ID, &r.Session, &r.Tmux, &r.Generation, &r.State, &r.AtMs)
		return r, err
	}, workID)
}

// PutShellReserve implements [workstate.ResourceBook]. The session and the tmux name of an existing reserve are kept.
func (s *Store) PutShellReserve(ctx context.Context, workID string, r workstate.ShellReserve) error {
	if workID == "" || r.ID == "" {
		return errors.New("worksqlite: a reserve needs a work and an id")
	}
	if _, err := s.db.ExecContext(ctx, upsertShellReserveSQL, workID, r.ID, r.Session, r.Tmux, r.Generation, r.State, r.AtMs); err != nil {
		return fmt.Errorf("write shell reserve of work %q: %w", workID, err)
	}
	return nil
}

// DeleteShellReserve implements [workstate.ResourceBook].
func (s *Store) DeleteShellReserve(ctx context.Context, workID, id string) error {
	if _, err := s.db.ExecContext(ctx, deleteShellReserveSQL, workID, id); err != nil {
		return fmt.Errorf("delete shell reserve of work %q: %w", workID, err)
	}
	return nil
}

// BumpFolderGeneration implements [workstate.ResourceBook].
func (s *Store) BumpFolderGeneration(ctx context.Context, workID string) error {
	if _, err := s.db.ExecContext(ctx, bumpFolderGenerationSQL, workID); err != nil {
		return fmt.Errorf("raise folder generation of work %q: %w", workID, err)
	}
	return nil
}

// bitsOf and signedOf keep the device and the inode of a file as the signed integer of the same bits, which SQLite stores.
func bitsOf(v int64) uint64   { return uint64(v) } //nolint:gosec // the same bits
func signedOf(v uint64) int64 { return int64(v) }  //nolint:gosec // the same bits
