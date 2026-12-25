package worksqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// ErrAssistantScope reports that the operation has no matching active Work scope.
var ErrAssistantScope = workstate.ErrAssistantScope

// ErrAssistantOrder reports that an earlier Work input still needs to settle.
var ErrAssistantOrder = errors.New("assistant Work input is out of order")

// ErrAssistantConflict reports conflicting data under a previously accepted key.
var ErrAssistantConflict = workstate.ErrAssistantConflict

var _ workstate.AssistantWorkJournal = (*Store)(nil)

type assistantScope struct {
	body      workleasev1.WorkScope
	cursor    int64
	stopEpoch int64
}

func readAssistantScope(ctx context.Context, tx *sql.Tx, id string) (assistantScope, error) {
	var current assistantScope
	var body []byte
	err := tx.QueryRowContext(ctx, `SELECT scope, work_seq, stop_epoch FROM assistant_work WHERE work_id = ?`, id).
		Scan(&body, &current.cursor, &current.stopEpoch)
	if errors.Is(err, sql.ErrNoRows) {
		return current, ErrAssistantScope
	}
	if err != nil {
		return assistantScope{}, err
	}
	if err := json.Unmarshal(body, &current.body); err != nil || !current.body.Valid() || current.body.WorkID != id {
		return assistantScope{}, ErrAssistantScope
	}
	return current, nil
}

// takes reports whether an ordered input of scope belongs to the Work's current scope: the same owner, Work and container, under the
// current route epoch or an earlier one. Core orders the inputs of a Work across its route epochs (IMPL-083 phase 4 rotation), so an input it
// queued before a rotation still comes in its place after Workcore moved to the next epoch.
func (a assistantScope) takes(scope workleasev1.WorkScope) bool {
	return sameAssistantWork(a.body, scope) && scope.ConversationID != "" &&
		scope.RouteEpoch <= a.body.RouteEpoch && scope.BindingEpoch <= a.body.BindingEpoch
}

func sameAssistantWork(a, b workleasev1.WorkScope) bool {
	return a.OwnerID == b.OwnerID && a.WorkID == b.WorkID && a.ContainerID == b.ContainerID
}

// advanceAssistantScope moves the Work to the scope of a later route epoch Core opened for it (IMPL-083 phase 4 rotation). Only a later epoch
// of the same owner, Work and container moves it, and only once no local attempt is open: the observations of an attempt name the scope
// it started under, and Core opens the next epoch only after the host accounted the leases of the earlier one.
func advanceAssistantScope(ctx context.Context, tx *sql.Tx, current assistantScope, next workleasev1.WorkScope, body []byte) error {
	if !sameAssistantWork(current.body, next) || next.RouteEpoch <= current.body.RouteEpoch || next.BindingEpoch < current.body.BindingEpoch {
		return ErrAssistantScope
	}
	var open bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM assistant_attempts WHERE work_id = ? AND process_closed = 0)`,
		next.WorkID).Scan(&open); err != nil {
		return err
	}
	if open {
		return ErrAssistantScope
	}
	_, err := tx.ExecContext(ctx, `UPDATE assistant_work SET scope = ?, route_epoch = ? WHERE work_id = ?`, body, next.RouteEpoch, next.WorkID)
	return err
}

func (s *Store) assistantTransaction(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// SaveAssistantGrant records a grant received on the authenticated Core or supervisor channel. A grant of a later route epoch of the
// same Work moves the Work to its scope once no local attempt is open (advanceAssistantScope); any other scope is refused.
func (s *Store) SaveAssistantGrant(ctx context.Context, grant workleasev1.RouteGrant) error {
	if !grant.Valid() {
		return workleasev1.ErrInvalid
	}
	scopeBody, err := json.Marshal(grant.Scope)
	if err != nil {
		return err
	}
	grantBody, err := json.Marshal(grant)
	if err != nil {
		return err
	}
	return s.assistantTransaction(ctx, func(tx *sql.Tx) error {
		var ownerID, containerID string
		var stoppedSeq int64
		err := tx.QueryRowContext(ctx, `SELECT w.owner_id, COALESCE(f.container_id, ''), w.stopped_seq FROM works w LEFT JOIN work_folders f ON f.work_id = w.id WHERE w.id = ?`, grant.Scope.WorkID).
			Scan(&ownerID, &containerID, &stoppedSeq)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (ownerID != grant.Scope.OwnerID || containerID != grant.Scope.ContainerID || stoppedSeq != 0)) {
			return ErrAssistantScope
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO assistant_work(work_id, scope, route_epoch)
			VALUES (?, ?, ?) ON CONFLICT(work_id) DO NOTHING`, grant.Scope.WorkID, scopeBody, grant.Scope.RouteEpoch); err != nil {
			return err
		}
		current, err := readAssistantScope(ctx, tx, grant.Scope.WorkID)
		if err != nil {
			return err
		}
		if current.stopEpoch != 0 {
			return ErrAssistantScope
		}
		if current.body != grant.Scope {
			if err := advanceAssistantScope(ctx, tx, current, grant.Scope, scopeBody); err != nil {
				return err
			}
		}
		return saveAssistantRoute(ctx, tx, grant, grantBody)
	})
}

func saveAssistantRoute(ctx context.Context, tx *sql.Tx, grant workleasev1.RouteGrant, body []byte) error {
	var stored []byte
	err := tx.QueryRowContext(ctx, `SELECT grant_body FROM assistant_routes WHERE work_id = ? AND route_epoch = ? AND lane = ? AND first_counter = ?`,
		grant.Scope.WorkID, grant.Scope.RouteEpoch, grant.Route, grant.FirstCounter).Scan(&stored)
	if err == nil {
		if bytes.Equal(stored, body) {
			return nil
		}
		return ErrAssistantConflict
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO assistant_routes(work_id, route_epoch, lane, first_counter, grant_body)
		VALUES (?, ?, ?, ?, ?)`, grant.Scope.WorkID, grant.Scope.RouteEpoch, grant.Route, grant.FirstCounter, body)
	return err
}

// ApplyWorkInput commits a verified gap tombstone and its cursor. Live inputs require the accompanying command.
func (s *Store) ApplyWorkInput(ctx context.Context, input workbridgev1.WorkInput) (workbridgev1.WorkInputAck, error) {
	ack, _, err := s.applyAssistantInput(ctx, input, "", nil, nil)
	return ack, err
}

// ApplyAssistantCommand commits a leased command, its outcome and the Work input cursor in one transaction.
func (s *Store) ApplyAssistantCommand(ctx context.Context, input workbridgev1.WorkInput, fingerprint string, transition workstate.Transition) (workbridgev1.WorkInputAck, workstate.Receipt, error) {
	if fingerprint == "" || transition == nil {
		return workbridgev1.WorkInputAck{}, workstate.Receipt{}, workleasev1.ErrInvalid
	}
	return s.applyAssistantInput(ctx, input, fingerprint, transition, nil)
}

func (s *Store) applyAssistantInput(ctx context.Context, input workbridgev1.WorkInput, fingerprint string, transition workstate.Transition, wake *workconvv1.WakeAck) (workbridgev1.WorkInputAck, workstate.Receipt, error) {
	return s.applyAssistantInputWith(ctx, input, fingerprint, transition, wake, nil)
}

func (s *Store) applyAssistantInputWith(ctx context.Context, input workbridgev1.WorkInput, fingerprint string, transition workstate.Transition, wake *workconvv1.WakeAck, claim *workstate.LocalClaim) (workbridgev1.WorkInputAck, workstate.Receipt, error) {
	if wire.CheckVersion(input.V) != nil || input.Validate() != nil || (input.Gap != nil) != (transition == nil) {
		return workbridgev1.WorkInputAck{}, workstate.Receipt{}, workleasev1.ErrInvalid
	}
	body, err := json.Marshal(input)
	if err != nil {
		return workbridgev1.WorkInputAck{}, workstate.Receipt{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return workbridgev1.WorkInputAck{}, workstate.Receipt{}, err
	}
	defer func() { _ = tx.Rollback() }()
	result, err := s.recordAssistantInput(ctx, tx, input, body, fingerprint, transition)
	if err != nil {
		return workbridgev1.WorkInputAck{}, workstate.Receipt{}, err
	}
	if wake != nil {
		if !result.receipt.Applied {
			return workbridgev1.WorkInputAck{}, workstate.Receipt{}, errors.Join(result.refusal, ErrAssistantScope)
		}
		if err := recordAssistantWake(ctx, tx, *wake); err != nil {
			return workbridgev1.WorkInputAck{}, workstate.Receipt{}, err
		}
	}
	if claim != nil && result.write && result.receipt.Applied && !result.receipt.Replayed {
		if err := s.claimLocalItem(ctx, tx, input, *claim, result.state); err != nil {
			return workbridgev1.WorkInputAck{}, workstate.Receipt{}, err
		}
	}
	if err := s.commitWork(tx, result.change); err != nil {
		return workbridgev1.WorkInputAck{}, workstate.Receipt{}, err
	}
	return workbridgev1.WorkInputAck{
		Header: wire.V1(), Scope: input.Scope, InputID: input.Origin.InputID, WorkSeq: input.Origin.WorkSeq, Digest: input.Digest,
	}, result.receipt, nil
}

func (s *Store) recordAssistantInput(ctx context.Context, tx *sql.Tx, input workbridgev1.WorkInput, body []byte, fingerprint string, transition workstate.Transition) (step, error) {
	id := input.Scope.WorkID
	seq := input.Origin.WorkSeq
	var stored []byte
	var storedFingerprint string
	err := tx.QueryRowContext(ctx, `SELECT body, command_digest FROM assistant_inputs WHERE work_id = ? AND work_seq = ?`, id, seq).
		Scan(&stored, &storedFingerprint)
	if err == nil {
		return replayAssistantInput(ctx, tx, input, body, fingerprint, stored, storedFingerprint)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return step{}, err
	}
	current, err := readAssistantScope(ctx, tx, id)
	if err != nil {
		return step{}, err
	}
	if !current.takes(input.Scope) {
		return step{}, ErrAssistantScope
	}
	if seq != current.cursor+1 {
		return step{}, ErrAssistantOrder
	}
	var unresolved bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM assistant_steers
		WHERE work_id = ? AND work_seq = ? AND disposition = 'pending')`, id, seq).Scan(&unresolved); err != nil {
		return step{}, err
	}
	if unresolved {
		return step{}, ErrAssistantOrder
	}
	var result step
	var commandID any
	if transition != nil {
		if current.stopEpoch != 0 {
			return step{}, ErrAssistantScope
		}
		commandID = input.CommandID
		result, err = s.applyInTx(ctx, tx, id, "site:"+input.CommandID, fingerprint, func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
			if err := checkAssistantOwner(st, input); err != nil {
				return st, nil, nil, err
			}
			return transition(st)
		}, nil, nil)
		if err != nil {
			return step{}, err
		}
		// A legacy receipt cannot establish that this sequence was atomically applied.
		if !result.write || result.receipt.Replayed {
			return step{}, ErrAssistantConflict
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO assistant_inputs(work_id, work_seq, input_id, command_id, body, command_digest)
		VALUES (?, ?, ?, ?, ?, ?)`, id, seq, input.Origin.InputID, commandID, body, fingerprint); err != nil {
		return step{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE assistant_work SET work_seq = ? WHERE work_id = ?`, seq, id)
	return result, err
}

func replayAssistantInput(ctx context.Context, tx *sql.Tx, input workbridgev1.WorkInput, body []byte, fingerprint string, stored []byte, storedFingerprint string) (step, error) {
	if !bytes.Equal(stored, body) || fingerprint != storedFingerprint {
		return step{}, ErrAssistantConflict
	}
	if input.Gap != nil {
		return step{}, nil
	}
	receipt, ok, err := readReceipt(ctx, tx, input.Scope.WorkID, "site:"+input.CommandID)
	if err != nil {
		return step{}, err
	}
	if !ok || receipt.Fingerprint != fingerprint {
		return step{}, fmt.Errorf("%w: ordered command receipt missing or changed", ErrAssistantConflict)
	}
	receipt.Replayed = true
	return step{receipt: receipt}, nil
}

func checkAssistantOwner(st work.State, input workbridgev1.WorkInput) error {
	if st.Work.ID != input.Scope.WorkID || st.Work.OwnerID != input.Scope.OwnerID {
		return ErrAssistantScope
	}
	return nil
}
