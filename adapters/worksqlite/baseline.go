package worksqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// WriteBaseline writes the projection baseline of the work in one write transaction. The state is read inside the
// transaction, so the snapshot is consistent with the journal position it names. The events are baseline_start, one
// or more snapshot events, and baseline_end, with the next consecutive sequence numbers and no domain transition;
// the entities are stored once, in those events. It returns the sequence of baseline_start.
func (s *Store) WriteBaseline(ctx context.Context, workID string) (int64, error) {
	if workID == "" {
		return 0, errors.New("worksqlite: work id is required")
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return 0, fmt.Errorf("begin work baseline: %w", err)
	}
	start, err := s.writeBaselineInTx(ctx, tx, workID)
	if err != nil {
		return 0, rollbackAfter(tx, err)
	}
	if err := s.commitWork(tx, baselineChange); err != nil {
		return 0, fmt.Errorf("commit work baseline: %w", err)
	}
	return start, nil
}

// writeBaselineInTx builds the baseline rows from the state inside tx, writes them with consecutive sequence
// numbers and advances the next sequence of the work.
func (s *Store) writeBaselineInTx(ctx context.Context, tx *sql.Tx, workID string) (int64, error) {
	state, registered, err := loadState(ctx, tx, workID)
	if err != nil {
		return 0, err
	}
	if !registered {
		return 0, workstate.ErrUnknownWork
	}
	rows, err := baselineRows(state, s.clock.Now())
	if err != nil {
		return 0, err
	}
	start := state.NextSeq
	for i := range rows {
		rows[i].Seq = start + int64(i)
		if err := appendJournalRow(ctx, tx, workID, rows[i]); err != nil {
			return 0, err
		}
	}
	next := start + int64(len(rows))
	if _, err := tx.ExecContext(ctx, advanceNextSeqSQL, next, workstate.ProjectionBaseline, workID); err != nil {
		return 0, fmt.Errorf("advance sequence of work %q: %w", workID, err)
	}
	return start, nil
}

// baselineRows returns the baseline_start, snapshot and baseline_end rows of the state s, without sequence numbers.
func baselineRows(s work.State, now time.Time) ([]journalRow, error) {
	at := nowText(now)
	origin := string(threadcore.OriginSystem)
	start, err := json.Marshal(baselineStart{Work: workOf(s.Work), ThroughSeq: s.NextSeq - 1})
	if err != nil {
		return nil, fmt.Errorf("encode baseline start: %w", err)
	}
	chunks, err := snapshotChunks(s)
	if err != nil {
		return nil, err
	}
	end, err := json.Marshal(baselineEnd{SnapshotEvents: len(chunks)})
	if err != nil {
		return nil, fmt.Errorf("encode baseline end: %w", err)
	}
	rows := make([]journalRow, 0, len(chunks)+2)
	rows = append(rows, journalRow{Kind: workbridgev1.EventBaselineStart, Origin: origin, At: at, Payload: start})
	for _, c := range chunks {
		rows = append(rows, journalRow{Kind: kindBaselineSnapshot, Origin: origin, At: at, Payload: c})
	}
	rows = append(rows, journalRow{Kind: workbridgev1.EventBaselineEnd, Origin: origin, At: at, Payload: end})
	return rows, nil
}
