package worksqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/telemetry"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

const (
	// journalEpochSQL reads the journal epoch of the database, the value migration 0069 created with it.
	journalEpochSQL     = `SELECT epoch FROM journal_epoch WHERE id = 1`
	insertProvenanceSQL = `INSERT INTO publication_provenance (work_id, journal_epoch, seq, execution_request_id, traceparent,
		source_kind, source_id, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
	selectProvenanceSQL = `SELECT seq, execution_request_id, traceparent, source_kind, source_id, created_at
		FROM publication_provenance WHERE work_id = ? AND journal_epoch = ? AND seq = ?`
	rangeProvenanceSQL = `SELECT seq, execution_request_id, traceparent, source_kind, source_id, created_at
		FROM publication_provenance WHERE work_id = ? AND journal_epoch = ? AND seq BETWEEN ? AND ? ORDER BY seq`
	floorProvenanceSQL = `SELECT through_seq FROM publication_provenance_floor WHERE work_id = ?`
)

// The SQLite journal of a work keeps the provenance records of its positions.
var _ workstate.ProvenanceJournal = (*Store)(nil)

// EventProvenance returns the provenance records of the positions of workID from seq from through seq to, in order. A
// position written before the records existed has no record and is not returned.
func (s *Store) EventProvenance(ctx context.Context, workID string, from, to int64) ([]workstate.Provenance, error) {
	if from > to {
		return nil, fmt.Errorf("worksqlite: provenance range %d to %d is empty", from, to)
	}
	epoch, err := journalEpochOf(ctx, s.db)
	if err != nil {
		return nil, err
	}
	return queryAll(ctx, s.db, rangeProvenanceSQL, scanProvenance, workID, epoch, from, to)
}

// ProvenanceFloor returns the last position of workID written before the records existed, or 0 for a work that had none.
func (s *Store) ProvenanceFloor(ctx context.Context, workID string) (int64, error) {
	var floor int64
	err := s.db.QueryRowContext(ctx, floorProvenanceSQL, workID).Scan(&floor)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read provenance floor of work %q: %w", workID, err)
	}
	return floor, nil
}

// scanProvenance reads one provenance record.
func scanProvenance(rows *sql.Rows) (workstate.Provenance, error) {
	var p workstate.Provenance
	err := rows.Scan(&p.Seq, &p.ExecutionRequestID, &p.TraceParent, &p.SourceKind, &p.SourceID, &p.CreatedAt)
	return p, err
}

// journalEpochOf returns the journal epoch of the database that q reads. Migration 0069 creates it with the database, so every
// record of this database carries it, and a record of another database never matches.
func journalEpochOf(ctx context.Context, q querier) (int64, error) {
	var epoch int64
	if err := q.QueryRowContext(ctx, journalEpochSQL).Scan(&epoch); err != nil {
		return 0, fmt.Errorf("read the journal epoch: %w", err)
	}
	return epoch, nil
}

// provenanceOf derives the record of the journal row that is about to be written by the append call whose trace parent is
// traceparent. The execution request comes from the candidate of an assistant publication event and is empty for any other
// event. The trace parent is the one of the append call, and empty when the call carries no span. The source is the origin and
// the command reference the journal already stores; the record mirrors them, so an event the journal accepts is never refused
// for its source.
func provenanceOf(row journalRow, traceparent string) (workstate.Provenance, error) {
	execID := ""
	if row.Kind == workconvv1.JournalCandidateKind {
		c, err := workconvv1.DecodeJournalCandidate(row.Payload)
		if err != nil {
			return workstate.Provenance{}, fmt.Errorf("candidate of the event: %w", err)
		}
		execID = c.ExecutionRequestID
	}
	return workstate.Provenance{
		Seq: row.Seq, ExecutionRequestID: execID, TraceParent: traceparent, SourceKind: row.Origin, SourceID: row.CommandRef,
		CreatedAt: row.At,
	}, nil
}

// insertProvenance writes the record of the position row.Seq in tx, the transaction that stores its event, with the trace
// parent of the context of the append. A record is written once: a repeat that carries the same record is accepted, and one
// that differs is refused, never overwritten. The stored record is read first, because the schema refuses a second insert of
// a position (IMPL-083 phase 5 S01).
func insertProvenance(ctx context.Context, tx *sql.Tx, workID string, row journalRow) error {
	p, err := provenanceOf(row, telemetry.Traceparent(ctx))
	if err != nil {
		return fmt.Errorf("provenance of event %d: %w", row.Seq, err)
	}
	epoch, err := journalEpochOf(ctx, tx)
	if err != nil {
		return err
	}
	stored, found, err := readProvenance(ctx, tx, workID, epoch, row.Seq)
	if err != nil {
		return err
	}
	if found {
		if !sameRecord(stored, p) {
			return fmt.Errorf("worksqlite: provenance of event %d of work %q differs from the stored record", row.Seq, workID)
		}
		return nil
	}
	if _, err := tx.ExecContext(ctx, insertProvenanceSQL, workID, epoch, p.Seq, p.ExecutionRequestID,
		p.TraceParent, p.SourceKind, p.SourceID, p.CreatedAt); err != nil {
		return fmt.Errorf("insert provenance of event %d: %w", row.Seq, err)
	}
	return nil
}

// sameRecord reports whether stored is the record p of the same position. The trace parent is not compared: a repeat of the
// write of an event under another span is the same record, and the stored trace parent stays the one of the first write.
func sameRecord(stored, p workstate.Provenance) bool {
	stored.TraceParent = p.TraceParent
	return stored == p
}

// readProvenance reads the stored record of the position seq of workID under epoch in tx; found is false when the position has
// none.
func readProvenance(ctx context.Context, tx *sql.Tx, workID string, epoch, seq int64) (out workstate.Provenance, found bool, err error) {
	err = tx.QueryRowContext(ctx, selectProvenanceSQL, workID, epoch, seq).Scan(
		&out.Seq, &out.ExecutionRequestID, &out.TraceParent, &out.SourceKind, &out.SourceID, &out.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return out, false, nil
	}
	if err != nil {
		return out, false, fmt.Errorf("read provenance of event %d: %w", seq, err)
	}
	return out, true, nil
}
