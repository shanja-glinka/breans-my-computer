package worksqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const (
	// localClaimGrace is how long a new claim waits before the retry pass may route it: the route that follows the intake
	// takes it first.
	localClaimGrace = 30 * time.Second
	// localClaimHold bounds how long a pending claim keeps its item from the general schedule, so an item claimed by a lane that
	// is gone does not wait for ever.
	localClaimHold = 10 * time.Minute
	// localClaimBackoff and localClaimBackoffMax space the retries of a claim the route could not take.
	localClaimBackoff    = 5 * time.Second
	localClaimBackoffMax = 2 * time.Minute
)

// ApplyAssistantClaim is ApplyAssistantCommand for an owner message whose item the local lane takes (IMPL-083 phase 4 L4W): when the
// command makes the item of the claim ready for the representative and the current route epoch of the Work has a local grant, the
// same transaction claims the item, so the general schedule never starts it before the route of the lane does.
func (s *Store) ApplyAssistantClaim(ctx context.Context, input workbridgev1.WorkInput, fingerprint string, transition workstate.Transition, claim workstate.LocalClaim) (workbridgev1.WorkInputAck, workstate.Receipt, error) {
	if fingerprint == "" || transition == nil {
		return workbridgev1.WorkInputAck{}, workstate.Receipt{}, workleasev1.ErrInvalid
	}
	return s.applyAssistantInputWith(ctx, input, fingerprint, transition, nil, &claim)
}

// claimLocalItem writes the pending claim of an owner message after its command was applied, in the same transaction.
func (s *Store) claimLocalItem(ctx context.Context, tx *sql.Tx, input workbridgev1.WorkInput, claim workstate.LocalClaim, st work.State) error {
	// A message with files stays with the general schedule: the Bridge turn stages its files, the local turn does not yet.
	if claim.ItemID == "" || claim.Text == "" || len(claim.Files) > 0 || st.Work.RepresentativeID == "" {
		return nil
	}
	it, ok := st.Item(claim.ItemID)
	if !ok || it.State != work.ItemReady || it.AssigneeID != st.Work.RepresentativeID {
		return nil
	}
	var local bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM assistant_routes r JOIN assistant_work w ON w.work_id = r.work_id
		WHERE r.work_id = ? AND r.lane = 'l' AND r.route_epoch = w.route_epoch)`, input.Scope.WorkID).Scan(&local); err != nil || !local {
		return err
	}
	now := s.clock.Now()
	_, err := tx.ExecContext(ctx, `INSERT INTO assistant_local_claims(work_id, item_id, input_id, work_seq, text, state, tries, next_at, hold_until)
		VALUES (?, ?, ?, ?, ?, 'pending', 0, ?, ?)
		ON CONFLICT(work_id, item_id) DO UPDATE SET input_id = excluded.input_id, work_seq = excluded.work_seq, text = excluded.text,
			state = 'pending', tries = 0, next_at = excluded.next_at, hold_until = excluded.hold_until`,
		input.Scope.WorkID, claim.ItemID, input.Origin.InputID, input.Origin.WorkSeq, claim.Text,
		now.Add(localClaimGrace).UnixMilli(), now.Add(localClaimHold).UnixMilli())
	return err
}

// ApplyHeld reads the local assistant claims and occupied peer project paths in the same transaction that starts attempts.
func (s *Store) ApplyHeld(ctx context.Context, workID, commandID, fingerprint string, held func(items, projectPeerPaths []string), fn workstate.Transition) (workstate.Receipt, work.State, error) {
	return s.applyTx(ctx, workID, commandID, fingerprint, fn, nil, nil, func(ctx context.Context, tx *sql.Tx) error {
		items, err := heldLocalItems(ctx, tx, workID, s.clock.Now().UnixMilli())
		if err != nil {
			return err
		}
		paths, err := occupiedProjectPaths(ctx, tx, workID)
		if err == nil {
			held(items, paths)
		}
		return err
	})
}

func heldLocalItems(ctx context.Context, tx *sql.Tx, workID string, nowMs int64) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT item_id FROM assistant_local_claims WHERE work_id = ? AND state = 'pending' AND hold_until > ?
		ORDER BY item_id`, workID, nowMs)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// routeLocalClaim marks the pending claim of the item routed, in the transaction of its Start.
func routeLocalClaim(ctx context.Context, tx *sql.Tx, workID, itemID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE assistant_local_claims SET state = 'routed' WHERE work_id = ? AND item_id = ? AND state = 'pending'`,
		workID, itemID)
	return err
}

// DueLocalClaims returns up to limit pending claims whose retry is due, the oldest first.
func (s *Store) DueLocalClaims(ctx context.Context, limit int) ([]workstate.LocalClaim, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.item_id, c.input_id, c.work_seq, c.text, w.scope FROM assistant_local_claims c
		JOIN assistant_work w ON w.work_id = c.work_id
		WHERE c.state = 'pending' AND c.next_at <= ? ORDER BY c.next_at, c.work_id, c.item_id LIMIT ?`, s.clock.Now().UnixMilli(), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []workstate.LocalClaim
	for rows.Next() {
		var c workstate.LocalClaim
		var scope []byte
		if err := rows.Scan(&c.ItemID, &c.InputID, &c.WorkSeq, &c.Text, &scope); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(scope, &c.Scope); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeferLocalClaim spaces the next retry of a pending claim the route could not take; after maxTries tries it releases the claim.
// A claim that is no longer pending, or that a newer input replaced, is left as it is.
func (s *Store) DeferLocalClaim(ctx context.Context, claim workstate.LocalClaim, maxTries int) error {
	var tries int
	err := s.db.QueryRowContext(ctx, `SELECT tries FROM assistant_local_claims WHERE work_id = ? AND item_id = ? AND input_id = ? AND state = 'pending'`,
		claim.Scope.WorkID, claim.ItemID, claim.InputID).Scan(&tries)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if tries+1 >= maxTries {
		return s.ReleaseLocalClaim(ctx, claim)
	}
	wait := min(localClaimBackoff<<tries, localClaimBackoffMax)
	_, err = s.db.ExecContext(ctx, `UPDATE assistant_local_claims SET tries = tries + 1, next_at = ?
		WHERE work_id = ? AND item_id = ? AND input_id = ? AND state = 'pending'`,
		s.clock.Now().Add(wait).UnixMilli(), claim.Scope.WorkID, claim.ItemID, claim.InputID)
	return err
}

// ReleaseLocalClaim gives the item of a pending claim back to the general schedule and wakes it.
func (s *Store) ReleaseLocalClaim(ctx context.Context, claim workstate.LocalClaim) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE assistant_local_claims SET state = 'released'
		WHERE work_id = ? AND item_id = ? AND input_id = ? AND state = 'pending'`, claim.Scope.WorkID, claim.ItemID, claim.InputID)
	if err != nil {
		return err
	}
	change := noWorkChange
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		change = deliveryChange
	}
	return s.commitWork(tx, change)
}
