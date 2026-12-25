package worksqlite

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// journalRow is one journal event before its digest is computed. Seq is set when the row is written.
type journalRow struct {
	Seq        int64
	Kind       string
	ItemID     string
	CommandRef string
	Origin     string
	At         string
	Payload    []byte
}

// appendJournalRow writes one row of the journal of workID with its digest. The digest is the sha256 of the bytes
// the push sends for the row, and it is stored with the row, so it never depends on a later rebuild. The provenance
// record of the position is written in the same transaction (IMPL-083 phase 5).
func appendJournalRow(ctx context.Context, tx *sql.Tx, workID string, row journalRow) error {
	digest, err := eventDigest(eventBody{
		Seq: row.Seq, Kind: row.Kind, ItemID: row.ItemID, CommandRef: row.CommandRef,
		Origin: row.Origin, At: row.At, Payload: row.Payload,
	})
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, insertEventSQL, workID, row.Seq, row.Kind, row.ItemID, row.CommandRef,
		row.Origin, row.At, string(row.Payload), digest); err != nil {
		return fmt.Errorf("insert event %d: %w", row.Seq, err)
	}
	return insertProvenance(ctx, tx, workID, row)
}

// journalEvents reads the stored events of a work from seq from, at most limit of them, in order.
func journalEvents(ctx context.Context, q querier, workID string, from int64, limit int) ([]workstate.JournalEvent, error) {
	return queryAll(ctx, q, selectEventsSQL, scanJournalEvent, workID, from, limit)
}

// scanJournalEvent reads one stored event. An event written before the projection payload existed has an empty
// payload, and the caller writes a baseline before it pushes such an event.
func scanJournalEvent(rows *sql.Rows) (workstate.JournalEvent, error) {
	var (
		e       workstate.JournalEvent
		payload string
	)
	err := rows.Scan(&e.Seq, &e.Kind, &e.ItemID, &e.CommandRef, &e.Origin, &e.At, &payload, &e.Digest)
	if payload != "" {
		e.Payload = []byte(payload)
	}
	return e, err
}

// nowText formats t as the stored time of an event: RFC 3339 with nanoseconds, in UTC.
func nowText(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}
