package worksqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

var _ workstate.Journal = (*Store)(nil)

// Projection returns the push position and the projection state of the work, or [workstate.ErrUnknownWork].
func (s *Store) Projection(ctx context.Context, workID string) (workstate.ProjectionStatus, error) {
	var st workstate.ProjectionStatus
	err := s.db.QueryRowContext(ctx, selectProjectionSQL, workID).Scan(&st.PushedSeq, &st.State, &st.LocalOnly)
	if errors.Is(err, sql.ErrNoRows) {
		return workstate.ProjectionStatus{}, workstate.ErrUnknownWork
	}
	if err != nil {
		return workstate.ProjectionStatus{}, fmt.Errorf("read projection of work %q: %w", workID, err)
	}
	return st, nil
}

// SetPushedSeq stores the sequence Core confirmed last for the work. The work must be registered.
func (s *Store) SetPushedSeq(ctx context.Context, workID string, seq int64) error {
	if seq < 0 {
		return fmt.Errorf("worksqlite: pushed sequence %d is negative", seq)
	}
	return s.updateWork(ctx, updatePushedSeqSQL, seq, workID)
}

// SetProjectionState stores one of the projection states of package workstate. Any other state is an error.
func (s *Store) SetProjectionState(ctx context.Context, workID, state string) error {
	switch state {
	case workstate.ProjectionNone, workstate.ProjectionBoundElsewhere, workstate.ProjectionBaseline:
	default:
		return fmt.Errorf("worksqlite: projection state %q is unknown", state)
	}
	return s.updateWork(ctx, updateProjectionStateSQL, state, workID)
}

// updateWork runs one single-row update of a work and reports an unregistered work.
func (s *Store) updateWork(ctx context.Context, query string, value any, workID string) error {
	res, err := s.db.ExecContext(ctx, query, value, workID)
	if err != nil {
		return fmt.Errorf("update work %q: %w", workID, err)
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("update work %q: %w", workID, err)
	}
	if changed == 0 {
		return workstate.ErrUnknownWork
	}
	return nil
}

// JournalEvents returns up to limit stored events of the work with seq at least from, in order. From and limit must
// be positive.
func (s *Store) JournalEvents(ctx context.Context, workID string, from int64, limit int) ([]workstate.JournalEvent, error) {
	if from < 1 || limit < 1 {
		return nil, fmt.Errorf("worksqlite: journal read from %d with limit %d is not positive", from, limit)
	}
	events, err := journalEvents(ctx, s.db, workID, from, limit)
	if err != nil || len(events) == 0 {
		return events, err
	}
	// The words of an exchange leave the computer only while the latest answer of Core allows the exchange of the work (IMPL-072 A8, D-148 item 9):
	// an event written while it did keeps them in the journal, and an export after Core took that back sends the event without them. The digest
	// stays the one of the stored event: Core compares digests of a repeated event and never recomputes one from the payload.
	var exchange int64
	if err := s.db.QueryRowContext(ctx, selectWorkExchangeSQL, workID).Scan(&exchange); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("read the exchange of work %q: %w", workID, err)
	}
	if exchange != 0 {
		return events, nil
	}
	for i := range events {
		if events[i].Payload, err = withholdExchangeWords(events[i].Payload); err != nil {
			return nil, fmt.Errorf("event %d of work %q: %w", events[i].Seq, workID, err)
		}
	}
	return events, nil
}

// Tail returns the sequence of the last stored event of the work, or 0 when it holds none. The sequence of the next
// event is kept on the work, so the tail is that sequence minus one. An unregistered work is [workstate.ErrUnknownWork].
func (s *Store) Tail(ctx context.Context, workID string) (int64, error) {
	var tail int64
	err := s.db.QueryRowContext(ctx, selectTailSQL, workID).Scan(&tail)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, workstate.ErrUnknownWork
	}
	if err != nil {
		return 0, fmt.Errorf("read journal tail of work %q: %w", workID, err)
	}
	return tail, nil
}

// Receipt returns the stored receipt of a command of the work and whether one exists.
func (s *Store) Receipt(ctx context.Context, workID, commandID string) (workstate.Receipt, bool, error) {
	return readReceipt(ctx, s.db, workID, commandID)
}
