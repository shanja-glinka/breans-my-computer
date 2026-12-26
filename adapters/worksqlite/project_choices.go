package worksqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// projectChoiceAge covers the time a team request can wait for the owner.
const projectChoiceAge = 8 * 24 * time.Hour

// SaveProjectChoice remembers the checked folder locally and expires older choices in the same transaction.
// A repeated choice replaces only the path for this request. It never creates a work folder.
func (s *Store) SaveProjectChoice(ctx context.Context, id, path string) error {
	if id == "" || len(id) > workbridgev1.MaxIDBytes || !filepath.IsAbs(path) || len(path) > workbridgev1.MaxFolderPathBytes {
		return errors.New("worksqlite: invalid project choice")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin project choice: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := s.clock.Now()
	if _, err := tx.ExecContext(ctx, "DELETE FROM project_choices WHERE chosen_at < ?", now.Add(-projectChoiceAge).UnixMilli()); err != nil {
		return fmt.Errorf("expire project choices: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_choices(request_id, path, chosen_at) VALUES (?, ?, ?)
ON CONFLICT(request_id) DO UPDATE SET path = excluded.path, chosen_at = excluded.chosen_at`, id, path, now.UnixMilli()); err != nil {
		return fmt.Errorf("save project choice: %w", err)
	}
	return tx.Commit()
}

// ProjectChoice returns a recent choice for the request. The caller must recheck the directory on disk.
func (s *Store) ProjectChoice(ctx context.Context, id string) (path string, found bool, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT path FROM project_choices WHERE request_id = ? AND chosen_at >= ?",
		id, s.clock.Now().Add(-projectChoiceAge).UnixMilli()).Scan(&path)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read project choice: %w", err)
	}
	return path, true, nil
}
