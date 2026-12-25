package worksqlite

import (
	"context"
	"database/sql"
	"fmt"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const (
	peerProjectPathsFilter = ` FROM work_resource AS own
		JOIN work_projects AS project ON project.work_id = own.work_id
		JOIN work_folders AS folder ON folder.work_id = own.work_id AND folder.path = own.path
		JOIN work_project_path_reservations AS lease ON lease.repo_dev = own.repo_dev AND lease.repo_ino = own.repo_ino
		WHERE own.work_id = ? AND lease.work_id <> own.work_id AND own.repo_ino <> 0
			AND own.kind = 'box' AND own.state = 'active' AND own.blocked = '' AND folder.mode = 'write'
			AND own.git_dir <> '' AND (lease.attempt <> '' OR EXISTS (
				SELECT 1 FROM work_resource AS peer JOIN work_folders AS bound
				ON bound.work_id = peer.work_id AND bound.path = peer.path
				WHERE peer.work_id = lease.work_id AND peer.repo_dev = lease.repo_dev AND peer.repo_ino = lease.repo_ino
					AND peer.state <> 'released' AND bound.mode = 'write'
			))`
	peerProjectPathsSQL     = `SELECT DISTINCT lease.path` + peerProjectPathsFilter
	peerProjectAddressesSQL = `SELECT DISTINCT lease.work_id, lease.path` + peerProjectPathsFilter +
		` AND (SELECT owner_id FROM works WHERE id = own.work_id) = (SELECT owner_id FROM works WHERE id = lease.work_id)
		ORDER BY lease.work_id`
	projectPathsBackfillSQL = `SELECT p.work_id FROM work_projects AS p
		JOIN work_resource AS r ON r.work_id = p.work_id
		WHERE r.kind = 'box' AND r.repo_ino <> 0 AND r.git_dir <> ''`
	putProjectPathSQL = `INSERT OR IGNORE INTO work_project_path_reservations(work_id, attempt, repo_dev, repo_ino, path)
		VALUES (?, ?, ?, ?, ?)`
	deleteProjectPathsSQL = `DELETE FROM work_project_path_reservations WHERE work_id = ? AND attempt = ?`
	projectWriteFolderSQL = `SELECT EXISTS (SELECT 1 FROM work_folders WHERE work_id = ? AND path = ? AND mode = 'write')`
)

func occupiedProjectPaths(ctx context.Context, tx *sql.Tx, id string) ([]string, error) {
	return queryAll(ctx, tx, peerProjectPathsSQL, scanProjectPathValue, id)
}

// ProjectPathPeers returns local same-owner candidates for an approved scope. The caller must enforce current exchange audience.
func (s *Store) ProjectPathPeers(ctx context.Context, id string, ownPaths []string, limit int) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, peerProjectAddressesSQL, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() && len(ids) < limit {
		var peer, path string
		if err := rows.Scan(&peer, &path); err != nil {
			return nil, err
		}
		if !slices.Contains(ids, peer) && work.ProjectPathsOverlap(ownPaths, []string{path}) {
			ids = append(ids, peer)
		}
	}
	return ids, rows.Err()
}

func scanProjectPathValue(rows *sql.Rows) (string, error) {
	var value string
	err := rows.Scan(&value)
	return value, err
}

func backfillProjectPaths(ctx context.Context, tx *sql.Tx) error {
	ids, err := queryAll(ctx, tx, projectPathsBackfillSQL, scanProjectPathValue)
	if err != nil {
		return err
	}
	for _, id := range ids {
		state, _, err := loadState(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := syncProjectPaths(ctx, tx, work.State{}, state); err != nil {
			return err
		}
	}
	return nil
}

func reservationRepo(r *work.Resource) (dev, ino uint64) {
	if r == nil || r.Kind != work.ResourceBox || r.State == work.ResourceReleased || r.Facts.GitDir == "" {
		return 0, 0
	}
	return r.Facts.RepoDev, r.Facts.RepoIno
}

// Scope-wide reservations follow the board. Attempt reservations are
// independent records, retained across role, project and folder changes until
// the corresponding attempt has a known terminal outcome.
func syncProjectPaths(ctx context.Context, tx *sql.Tx, prev, next work.State) error {
	if next.Project == nil || !next.Project.Boxes {
		return nil
	}
	id := next.Work.ID
	dev, ino := reservationRepo(next.Resource)
	previousDev, previousIno := reservationRepo(prev.Resource)
	var before, after []string
	if previousIno != 0 {
		before = prev.ProjectOccupiedPaths()
	}
	if ino != 0 {
		after = next.ProjectOccupiedPaths()
	}
	if dev != previousDev || ino != previousIno || !slices.Equal(before, after) {
		if _, err := tx.ExecContext(ctx, deleteProjectPathsSQL, id, ""); err != nil {
			return fmt.Errorf("replace board path reservations: %w", err)
		}
		if err := putProjectPaths(ctx, tx, id, "", dev, ino, after); err != nil {
			return err
		}
	}
	known := make(map[string]work.AttemptOutcome, len(prev.Attempts))
	for _, attempt := range prev.Attempts {
		known[attempt.ID] = attempt.Outcome
	}
	folderChecked, writeFolder := false, false
	for _, attempt := range next.Attempts {
		old, existed := known[attempt.ID]
		if existed && unresolvedProjectAttempt(old) && !unresolvedProjectAttempt(attempt.Outcome) {
			if _, err := tx.ExecContext(ctx, deleteProjectPathsSQL, id, attempt.ID); err != nil {
				return fmt.Errorf("release attempt path reservations: %w", err)
			}
		} else if !existed && unresolvedProjectAttempt(attempt.Outcome) && ino != 0 {
			paths := next.ProjectAttemptPaths(attempt.ItemID)
			if len(paths) == 0 {
				continue
			}
			if !folderChecked {
				if err := tx.QueryRowContext(ctx, projectWriteFolderSQL, id, next.Resource.Facts.Path).Scan(&writeFolder); err != nil {
					return fmt.Errorf("read project write folder: %w", err)
				}
				folderChecked = true
			}
			if writeFolder {
				if err := putProjectPaths(ctx, tx, id, attempt.ID, dev, ino, paths); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func unresolvedProjectAttempt(outcome work.AttemptOutcome) bool {
	return outcome == work.OutcomeOpen || outcome == work.OutcomeUnknownEffect
}

func putProjectPaths(ctx context.Context, tx *sql.Tx, id, attempt string, dev, ino uint64, paths []string) error {
	for _, path := range paths {
		if _, err := tx.ExecContext(ctx, putProjectPathSQL, id, attempt, signedOf(dev), signedOf(ino), path); err != nil {
			return fmt.Errorf("save project path reservation: %w", err)
		}
	}
	return nil
}
