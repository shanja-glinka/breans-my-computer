package worksqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// Pending lists up to limit requests that are not delivered yet, oldest first. The
// limit must be positive.
func (s *Store) Pending(ctx context.Context, limit int) ([]workstate.Pending, error) {
	if limit < 1 {
		return nil, fmt.Errorf("worksqlite: pending limit %d is not positive", limit)
	}
	return queryAll(ctx, s.db, selectPendingSQL, scanPending, limit)
}

// Ack marks the request with the id delivered at the clock time. Acknowledging a
// delivered request changes nothing, and an id that the outbox never wrote is an error.
func (s *Store) Ack(ctx context.Context, id int64) error {
	_, _, err := s.AckDelivery(ctx, id)
	return err
}

// AckDelivery acknowledges a request and returns its acceptance flag from the first ACK.
func (s *Store) AckDelivery(ctx context.Context, id int64) (acked, accepted bool, err error) {
	err = s.db.QueryRowContext(ctx, ackOutboxSQL, s.clock.Now().UTC().Format(time.RFC3339Nano), id).Scan(&accepted)
	if err == nil {
		return true, accepted, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, false, fmt.Errorf("ack outbox request %d: %w", id, err)
	}
	var count int64
	if err := s.db.QueryRowContext(ctx, countOutboxSQL, id).Scan(&count); err != nil {
		return false, false, fmt.Errorf("check outbox request %d: %w", id, err)
	}
	if count == 0 {
		return false, false, fmt.Errorf("worksqlite: outbox request %d is not written", id)
	}
	return false, false, nil
}

// MarkDeliveryAccepted preserves the accepted execute response across recovery of its ACK.
func (s *Store) MarkDeliveryAccepted(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, markOutboxAcceptedSQL, id)
	if err != nil {
		return fmt.Errorf("mark execute request %d accepted: %w", id, err)
	}
	count, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("read accepted execute change %d: %w", id, err)
	}
	if count != 1 {
		return fmt.Errorf("worksqlite: outbox request %d is not an execute request", id)
	}
	return nil
}

// scanPending reads one undelivered outbox row.
func scanPending(rows *sql.Rows) (workstate.Pending, error) {
	var (
		p    workstate.Pending
		kind string
	)
	err := rows.Scan(&p.ID, &p.WorkID, &kind, &p.Outgoing.ExecutionRequestID, &p.Outgoing.ItemID,
		&p.Outgoing.Generation, &p.Outgoing.ParticipantID)
	p.Outgoing.Kind = work.OutgoingKind(kind)
	p.Outgoing.WorkID = p.WorkID
	return p, err
}
