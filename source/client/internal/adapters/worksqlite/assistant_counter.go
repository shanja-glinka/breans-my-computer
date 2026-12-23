package worksqlite

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// AssistantStartsOfLease counts the attempts reserved under a lease: the next local execution takes the counter after them
// (IMPL-083 phase 4 §4.4). A concurrent reservation of the same counter loses in ReserveAssistantStart, which refuses a second
// body under one execution id.
func (s *Store) AssistantStartsOfLease(ctx context.Context, leaseID string) (int64, error) {
	if !workleasev1.ValidIDs(leaseID) {
		return 0, workleasev1.ErrInvalid
	}
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM assistant_attempts WHERE lease_id = ?`, leaseID).Scan(&n)
	return n, err
}

// AssistantStopEpoch returns the Stop epoch of an assistant Work, the one every start of it carries.
func (s *Store) AssistantStopEpoch(ctx context.Context, workID string) (int64, error) {
	var epoch int64
	err := s.db.QueryRowContext(ctx, `SELECT stop_epoch FROM assistant_work WHERE work_id = ?`, workID).Scan(&epoch)
	return epoch, err
}
