package worksqlite

import (
	"context"
	"fmt"
)

const (
	deleteParticipantNamesSQL = `DELETE FROM work_participant_names WHERE work_id = ?`
	insertParticipantNameSQL  = `INSERT INTO work_participant_names (work_id, participant_id, name) VALUES (?, ?, ?)`
	selectParticipantNamesSQL = `SELECT participant_id, name FROM work_participant_names WHERE work_id = ?`
)

// ReplaceParticipantNames stores the names of the participants of a registered work by participant id, in place of the ones it had.
func (s *Store) ReplaceParticipantNames(ctx context.Context, workID string, names map[string]string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("names of the participants of work %q: %w", workID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, deleteParticipantNamesSQL, workID); err != nil {
		return fmt.Errorf("names of the participants of work %q: %w", workID, err)
	}
	for id, name := range names {
		if _, err := tx.ExecContext(ctx, insertParticipantNameSQL, workID, id, name); err != nil {
			return fmt.Errorf("names of the participants of work %q: %w", workID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("names of the participants of work %q: %w", workID, err)
	}
	return nil
}

// ParticipantNames returns the names of the participants of a work by participant id; none for a work whose registration brought none.
func (s *Store) ParticipantNames(ctx context.Context, workID string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, selectParticipantNamesSQL, workID)
	if err != nil {
		return nil, fmt.Errorf("read the names of the participants of work %q: %w", workID, err)
	}
	defer func() { _ = rows.Close() }()
	names := map[string]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, fmt.Errorf("read the names of the participants of work %q: %w", workID, err)
		}
		names[id] = name
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the names of the participants of work %q: %w", workID, err)
	}
	return names, nil
}
