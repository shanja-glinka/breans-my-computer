package worksqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// RecordNote stores that the note of a work was written: the sequence of the journal it rests on and the time. The last failure is cleared.
func (s *Store) RecordNote(ctx context.Context, workID string, seq, atMs int64) error {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO work_note_status (work_id, written_seq, written_at_ms, error, error_at_ms) VALUES (?, ?, ?, '', 0)
ON CONFLICT(work_id) DO UPDATE SET written_seq = excluded.written_seq, written_at_ms = excluded.written_at_ms, error = '', error_at_ms = 0`, workID, seq, atMs); err != nil {
		return fmt.Errorf("record the note of work %q: %w", workID, err)
	}
	return nil
}

// RecordNoteFailure stores the last failure of the writing of the note of a work, a word of the platform (never a path), and its time; what
// was written before stays recorded.
func (s *Store) RecordNoteFailure(ctx context.Context, workID, reason string, atMs int64) error {
	if len(reason) > 200 {
		reason = reason[:200]
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO work_note_status (work_id, error, error_at_ms) VALUES (?, ?, ?)
ON CONFLICT(work_id) DO UPDATE SET error = excluded.error, error_at_ms = excluded.error_at_ms`, workID, reason, atMs); err != nil {
		return fmt.Errorf("record the note failure of work %q: %w", workID, err)
	}
	return nil
}

// NoteStatus returns what became of the writing of the note of a work; a work whose note was never tried has the zero value.
func (s *Store) NoteStatus(ctx context.Context, workID string) (workstate.NoteStatus, error) {
	var st workstate.NoteStatus
	err := s.db.QueryRowContext(ctx, `SELECT written_seq, written_at_ms, error, error_at_ms FROM work_note_status WHERE work_id = ?`, workID).
		Scan(&st.WrittenSeq, &st.WrittenAtMs, &st.Error, &st.ErrorAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return workstate.NoteStatus{}, nil
	}
	if err != nil {
		return workstate.NoteStatus{}, fmt.Errorf("read the note status of work %q: %w", workID, err)
	}
	return st, nil
}
