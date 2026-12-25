package worksqlite

import (
	"context"
	"fmt"
)

// OpenRun is an open attempt of a work whose run Core reported: the local core asks Core about the run of each one.
type OpenRun struct {
	// WorkID is the work of the attempt.
	WorkID string
	// ExecutionRequestID is the execution request of the attempt.
	ExecutionRequestID string
	// RunID is the run that Core reported for the request.
	RunID string
}

// RecordRunID keeps the run that Core reported for the execution request of an attempt (IMPL-083 phase 2, design D6). An empty run id
// or an unknown request writes nothing, and a run id that differs from the stored one replaces it and wakes the run waiter.
func (s *Store) RecordRunID(ctx context.Context, executionRequestID, runID string) error {
	if executionRequestID == "" || runID == "" {
		return nil
	}
	result, err := s.db.ExecContext(ctx, `UPDATE attempts SET run_id = ? WHERE execution_request_id = ? AND run_id <> ?`, runID, executionRequestID, runID)
	if err != nil {
		return fmt.Errorf("record run of execution request %q: %w", executionRequestID, err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("count recorded runs: %w", err)
	}
	if n > 0 {
		s.subMu.Lock()
		if s.runChanges != nil {
			close(s.runChanges)
			s.runChanges = nil
		}
		s.subMu.Unlock()
	}
	return nil
}

// RunChanges returns a channel that closes when a run ID is recorded after the call.
func (s *Store) RunChanges() <-chan struct{} {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	if s.runChanges == nil {
		s.runChanges = make(chan struct{})
	}
	return s.runChanges
}

// OpenRuns returns up to limit open attempts with a known run in execution request order, after the given cursor.
func (s *Store) OpenRuns(ctx context.Context, after string, limit int) ([]OpenRun, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT work_id, execution_request_id, run_id FROM attempts
		WHERE execution_request_id > ? AND outcome = '' AND run_id <> '' ORDER BY execution_request_id LIMIT ?`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("read open runs: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only rows, closed after the scan
	var out []OpenRun
	for rows.Next() {
		var r OpenRun
		if err := rows.Scan(&r.WorkID, &r.ExecutionRequestID, &r.RunID); err != nil {
			return nil, fmt.Errorf("scan open run: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read open runs: %w", err)
	}
	return out, nil
}
