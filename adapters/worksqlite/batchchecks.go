package worksqlite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

var _ workstate.BatchCheckStore = (*Store)(nil)

// PutBatchCheck stores the run of the checks of a batch (IMPL-072 A6, A7), replacing the record of the same batch and run: a run is
// written when it begins and again when it ends, and no run replaces another, so the runs of a window outlive a restart.
func (s *Store) PutBatchCheck(ctx context.Context, c workstate.BatchCheck) error {
	if c.WorkID == "" || c.BatchID == "" || c.State == "" || c.Run < 1 {
		return errors.New("worksqlite: a check of a batch needs the work, the batch, the number of its run and a state")
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("encode the check of batch %q: %w", c.BatchID, err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO batch_checks (work_id, batch_id, run, digest, state, record, started_at_ms, done_at_ms) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (work_id, batch_id, run) DO UPDATE SET digest = excluded.digest, state = excluded.state, record = excluded.record, started_at_ms = excluded.started_at_ms, done_at_ms = excluded.done_at_ms`,
		c.WorkID, c.BatchID, c.Run, c.Digest, c.State, string(raw), c.StartedAtMs, c.DoneAtMs); err != nil {
		return fmt.Errorf("store the check of batch %q: %w", c.BatchID, err)
	}
	return nil
}

// BatchChecks returns the runs of the checks of the batches of a work, oldest first by the time they began and their number.
func (s *Store) BatchChecks(ctx context.Context, workID string) ([]workstate.BatchCheck, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT state, record FROM batch_checks WHERE work_id = ? ORDER BY started_at_ms, run`, workID)
	if err != nil {
		return nil, fmt.Errorf("read the checks of the batches: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []workstate.BatchCheck
	for rows.Next() {
		var state, raw string
		if err := rows.Scan(&state, &raw); err != nil {
			return nil, fmt.Errorf("read a check of a batch: %w", err)
		}
		var c workstate.BatchCheck
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return nil, fmt.Errorf("decode a check of a batch of work %q: %w", workID, err)
		}
		// The column is the state the store checked; a record whose JSON says otherwise is read by the column.
		c.State = state
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the checks of the batches: %w", err)
	}
	return out, nil
}
