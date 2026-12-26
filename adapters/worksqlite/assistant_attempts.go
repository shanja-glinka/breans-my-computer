package worksqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

type assistantAttempt struct {
	start       workleasev1.StartRequest
	host        *workleasev1.LocalState
	nativeID    string
	inputs      []workleasev1.InputOrigin
	revision    int64
	pending     bool
	terminal    *workleasev1.LocalTerminalV1
	finalKey    *workleasev1.ActionKey
	finalDigest string
}

// ReserveAssistantStart holds the exact broker request and start outbox, using the same transaction as the Work attempt.
func (s *Store) ReserveAssistantStart(ctx context.Context, req workleasev1.StartRequest, transition workstate.Transition) error {
	if wire.CheckVersion(req.V) != nil || req.Validate() != nil || transition == nil {
		return workleasev1.ErrInvalid
	}
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	input, fresh, err := reserveAssistantStart(ctx, tx, req, body)
	if err != nil || !fresh {
		return err
	}
	fingerprint := workleasev1.Digest(body)
	result, err := s.applyInTx(ctx, tx, req.Scope.WorkID, "assistant-start:"+req.ExecutionRequestID, fingerprint, transition, nil, nil)
	if err != nil {
		return err
	}
	if result.refusal != nil {
		return result.refusal
	}
	if !result.write || !startedAssistantItem(result, req) {
		return ErrAssistantConflict
	}
	if err := routeLocalClaim(ctx, tx, req.Scope.WorkID, req.ItemID); err != nil {
		return err
	}
	inputs, err := json.Marshal([]workleasev1.InputOrigin{input.Origin})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO assistant_attempts(execution_id, work_id, item_id, lease_id, request, input_set, input_revision)
		VALUES (?, ?, ?, ?, ?, ?, 1)`, req.ExecutionRequestID, req.Scope.WorkID, req.ItemID, req.LeaseID, body, inputs)
	if err != nil {
		return err
	}
	return s.commitWork(tx, result.change)
}

func startedAssistantItem(result step, req workleasev1.StartRequest) bool {
	for _, a := range result.state.Attempts {
		if a.ExecutionRequestID == req.ExecutionRequestID && a.ItemID == req.ItemID &&
			a.ParticipantID == req.Participant.ParticipantID && a.ID == req.TurnID {
			return true
		}
	}
	return false
}

func reserveAssistantStart(ctx context.Context, tx *sql.Tx, req workleasev1.StartRequest, body []byte) (workbridgev1.WorkInput, bool, error) {
	var input workbridgev1.WorkInput
	var previous []byte
	err := tx.QueryRowContext(ctx, `SELECT request FROM assistant_attempts WHERE execution_id = ?`, req.ExecutionRequestID).Scan(&previous)
	if err == nil {
		if bytes.Equal(previous, body) {
			return input, false, nil
		}
		return input, false, ErrAssistantConflict
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return input, false, err
	}
	workID := req.Scope.WorkID
	current, err := readAssistantScope(ctx, tx, workID)
	if err != nil {
		return input, false, err
	}
	if current.body != req.Scope || current.stopEpoch != req.StopEpoch || current.stopEpoch != 0 {
		return input, false, ErrAssistantScope
	}
	var rawGrant []byte
	err = tx.QueryRowContext(ctx, `SELECT grant_body FROM assistant_routes WHERE work_id = ? AND route_epoch = ? AND lane = 'l' AND first_counter = ?`,
		workID, req.Scope.RouteEpoch, req.Grant.FirstCounter).Scan(&rawGrant)
	var storedGrant workleasev1.RouteGrant
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (json.Unmarshal(rawGrant, &storedGrant) != nil || storedGrant != req.Grant)) {
		return input, false, ErrAssistantScope
	}
	if err != nil {
		return input, false, err
	}
	input, err = assistantStartInput(ctx, tx, req)
	if err != nil {
		return input, false, err
	}
	var sameItem, held int
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE work_id = ? AND item_id = ?),
		COUNT(*) FILTER (WHERE lease_id = ?) FROM assistant_attempts WHERE process_closed = 0
		AND ((work_id = ? AND item_id = ?) OR lease_id = ?)`, workID, req.ItemID, req.LeaseID,
		workID, req.ItemID, req.LeaseID).Scan(&sameItem, &held)
	if err != nil {
		return input, false, err
	}
	if sameItem != 0 || held >= workleasev1.MaxParallel {
		return input, false, workstate.ErrNotAccepted
	}
	var issued int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM assistant_attempts WHERE lease_id = ?`, req.LeaseID).Scan(&issued); err != nil {
		return input, false, err
	}
	if issued >= workleasev1.MaxTurns {
		return input, false, workstate.ErrNotAccepted
	}
	return input, true, nil
}

func assistantStartInput(ctx context.Context, tx *sql.Tx, req workleasev1.StartRequest) (workbridgev1.WorkInput, error) {
	var input workbridgev1.WorkInput
	var raw []byte
	var applied bool
	err := tx.QueryRowContext(ctx, `SELECT i.body, r.applied FROM assistant_inputs i
		JOIN receipts r ON r.work_id = i.work_id AND r.command_id = 'site:' || i.command_id
		WHERE i.work_id = ? AND i.work_seq = ? AND i.input_id = ?`, req.Scope.WorkID, req.WorkSeq, req.InputID).Scan(&raw, &applied)
	if errors.Is(err, sql.ErrNoRows) {
		return input, ErrAssistantOrder
	}
	if err != nil {
		return input, err
	}
	if json.Unmarshal(raw, &input) != nil || input.Validate() != nil || input.Scope != req.Scope || !applied ||
		(input.ItemID != "" && input.ItemID != req.ItemID) {
		return input, ErrAssistantScope
	}
	switch input.Origin.SourceKind {
	case workleasev1.OwnerMessage, workleasev1.LinkedReply, workleasev1.ManualContinue:
		if input.Origin.OriginalAuthor != req.Scope.OwnerID || req.Context.Class != workleasev1.OwnerDialogue {
			return input, ErrAssistantScope
		}
	case workleasev1.AssignmentWake:
		if req.Context.Class != workleasev1.ScheduledAssignment {
			return input, ErrAssistantScope
		}
		if err := checkAssistantStartWake(ctx, tx, req, input); err != nil {
			return input, err
		}
	default:
		return input, ErrAssistantScope
	}
	return input, nil
}

// ReadAssistantStart returns an exact journaled Start and the last observed version. Work fenced since reservation cannot start.
func (s *Store) ReadAssistantStart(ctx context.Context, id string) (req workleasev1.StartRequest, version int64, pending bool, err error) {
	err = s.assistantTransaction(ctx, func(tx *sql.Tx) error {
		a, err := readAssistantAttempt(ctx, tx, id)
		if err != nil {
			return err
		}
		scope, err := readAssistantScope(ctx, tx, a.start.Scope.WorkID)
		if err != nil {
			return err
		}
		var cancelled bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM assistant_fences WHERE work_id = ? AND execution_id = ?)`,
			a.start.Scope.WorkID, id).Scan(&cancelled)
		if err != nil {
			return err
		}
		req = a.start
		pending = a.pending && scope.body == req.Scope && scope.stopEpoch == req.StopEpoch && !cancelled
		if a.host != nil {
			version = a.host.Version
		}
		return nil
	})
	return req, version, pending, err
}

func readAssistantAttempt(ctx context.Context, tx *sql.Tx, id string) (assistantAttempt, error) {
	var a assistantAttempt
	var start, host, inputs, terminal, final []byte
	err := tx.QueryRowContext(ctx, `SELECT request, host_state, native_turn_id, input_set, input_revision,
		start_pending, terminal, final_key, COALESCE(final_digest, '') FROM assistant_attempts WHERE execution_id = ?`, id).
		Scan(&start, &host, &a.nativeID, &inputs, &a.revision, &a.pending, &terminal, &final, &a.finalDigest)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrAssistantScope
	}
	if err != nil {
		return a, err
	}
	if json.Unmarshal(start, &a.start) != nil || a.start.Validate() != nil || a.start.ExecutionRequestID != id ||
		json.Unmarshal(inputs, &a.inputs) != nil || len(a.inputs) == 0 || !slices.ContainsFunc(a.inputs, func(i workleasev1.InputOrigin) bool {
		return i.InputID == a.start.InputID && i.WorkSeq == a.start.WorkSeq
	}) {
		return assistantAttempt{}, ErrAssistantConflict
	}
	if len(host) > 0 && (json.Unmarshal(host, &a.host) != nil || a.host == nil || a.host.Validate() != nil || a.host.Attempt != a.start.Attempt) ||
		len(terminal) > 0 && (json.Unmarshal(terminal, &a.terminal) != nil || a.terminal == nil || a.terminal.Validate() != nil) ||
		len(final) > 0 && (json.Unmarshal(final, &a.finalKey) != nil || a.finalKey == nil || !a.finalKey.Valid() || !workleasev1.ValidDigest(a.finalDigest)) {
		return assistantAttempt{}, ErrAssistantConflict
	}
	return a, nil
}

// LocalAssistantAttempt reports whether the attempt owns the local path instead of the legacy Bridge path.
func (s *Store) LocalAssistantAttempt(ctx context.Context, workID, id string) (bool, error) {
	var local bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM assistant_attempts WHERE work_id = ? AND execution_id = ?)`,
		workID, id).Scan(&local)
	return local, err
}

// AssistantRunEnded reports whether the execution is a turn of the local lane, and then whether its process is known to have ended.
func (s *Store) AssistantRunEnded(ctx context.Context, id string) (local, ended bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT process_closed FROM assistant_attempts WHERE execution_id = ?`, id).Scan(&ended)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	return err == nil, ended, err
}

// PendingAssistantStarts returns up to limit executions whose Start the Host has not accepted, oldest first. A Start that
// ReadAssistantStart does not report as pending (fenced, or of another stop epoch) is left out, and so is a journal row that
// cannot be read: such a row stays pending in the journal, unlisted.
func (s *Store) PendingAssistantStarts(ctx context.Context, limit int) ([]string, error) {
	if limit < 1 {
		return nil, workleasev1.ErrInvalid
	}
	ids, err := s.assistantStartIDs(ctx, `SELECT execution_id FROM assistant_attempts WHERE start_pending = 1 ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, id := range ids {
		if len(out) == limit {
			break
		}
		_, _, pending, err := s.ReadAssistantStart(ctx, id)
		if errors.Is(err, ErrAssistantConflict) || errors.Is(err, ErrAssistantScope) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if pending {
			out = append(out, id)
		}
	}
	return out, nil
}

// ActiveAssistantStarts returns up to limit started executions whose process is not closed, oldest first.
func (s *Store) ActiveAssistantStarts(ctx context.Context, limit int) ([]string, error) {
	if limit < 1 {
		return nil, workleasev1.ErrInvalid
	}
	return s.assistantStartIDs(ctx, `SELECT execution_id FROM assistant_attempts WHERE start_pending = 0 AND process_closed = 0 ORDER BY rowid LIMIT ?`, limit)
}

// assistantStartIDs reads the execution ids of one query in the order of the query.
func (s *Store) assistantStartIDs(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
