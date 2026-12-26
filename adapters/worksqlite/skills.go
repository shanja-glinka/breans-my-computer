package worksqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const maxStoredSkillSessionBytes = 16 << 20

var _ workstate.SkillStore = (*Store)(nil)

// ApplySkillCall atomically applies one native participant call, its domain effects, attempt metadata, and the durable
// response receipt. The session is keyed by the execution request; request IDs are idempotent within it.
func (s *Store) ApplySkillCall(
	ctx context.Context, workID, executionRequestID, requestID, fingerprint string, fn workstate.SkillTransition,
) (workstate.Receipt, work.State, json.RawMessage, error) {
	if workID == "" || executionRequestID == "" || requestID == "" || fn == nil {
		return workstate.Receipt{}, work.State{}, nil, errors.New("worksqlite: skill call needs work, attempt, request id, and transition")
	}
	if err := ctx.Err(); err != nil {
		return workstate.Receipt{}, work.State{}, nil, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return workstate.Receipt{}, work.State{}, nil, fmt.Errorf("begin participant skill call: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	state, registered, err := loadState(ctx, tx, workID)
	if err != nil {
		return workstate.Receipt{}, work.State{}, nil, err
	}
	if !registered {
		return workstate.Receipt{}, work.State{}, nil, workstate.ErrUnknownWork
	}
	session, err := loadSkillSession(ctx, tx, workID, executionRequestID)
	if err != nil {
		return workstate.Receipt{}, work.State{}, nil, err
	}
	for _, old := range session.Calls {
		if old.RequestID != requestID {
			continue
		}
		if old.Fingerprint != fingerprint {
			return workstate.Receipt{}, state, nil, workstate.ErrFingerprintMismatch
		}
		return workstate.Receipt{WorkID: workID, CommandID: requestID, Fingerprint: fingerprint, Applied: true, Replayed: true}, state, append(json.RawMessage(nil), old.Response...), nil
	}
	if len(session.Calls) >= 512 {
		return workstate.Receipt{}, state, nil, workstate.ErrSkillCallLimit
	}
	if err := addPriorSkillCoverage(ctx, tx, workID, executionRequestID, &session); err != nil {
		return workstate.Receipt{}, state, nil, err
	}
	if err := readProjectConditions(ctx, tx, state); err != nil {
		return workstate.Receipt{}, state, nil, err
	}
	next, events, outgoing, nextSession, response, err := fn(state, session)
	if err != nil {
		return workstate.Receipt{}, state, nil, fmt.Errorf("participant skill transition: %w", err)
	}
	if len(response) == 0 || !json.Valid(response) {
		return workstate.Receipt{}, state, nil, errors.New("worksqlite: participant skill response is not JSON")
	}
	if err := checkNext(workID, state, next, events, outgoing); err != nil {
		return workstate.Receipt{}, state, nil, err
	}
	encoded, err := marshalSkillSession(nextSession, session, requestID, fingerprint, response)
	if err != nil {
		return workstate.Receipt{}, state, nil, err
	}
	change, err := writeSkillTransition(ctx, tx, s, workID, executionRequestID, state, next, events, outgoing, encoded)
	if err != nil {
		return workstate.Receipt{}, state, nil, err
	}
	if err := s.commitWork(tx, change); err != nil {
		return workstate.Receipt{}, work.State{}, nil, fmt.Errorf("commit participant skill call: %w", err)
	}
	return workstate.Receipt{WorkID: workID, CommandID: requestID, Fingerprint: fingerprint, Applied: true, At: s.clock.Now()}, next, append(json.RawMessage(nil), response...), nil
}

// ReadSkillSession reads the Work and the metadata of one participant attempt in a read-only transaction; it records no call.
func (s *Store) ReadSkillSession(ctx context.Context, workID, executionRequestID string) (work.State, workstate.SkillSession, error) {
	if workID == "" || executionRequestID == "" {
		return work.State{}, workstate.SkillSession{}, errors.New("worksqlite: a skill session read needs work and attempt")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return work.State{}, workstate.SkillSession{}, fmt.Errorf("begin participant skill read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	state, registered, err := loadState(ctx, tx, workID)
	if err != nil {
		return work.State{}, workstate.SkillSession{}, err
	}
	if !registered {
		return work.State{}, workstate.SkillSession{}, workstate.ErrUnknownWork
	}
	session, err := loadSkillSession(ctx, tx, workID, executionRequestID)
	if err != nil {
		return work.State{}, workstate.SkillSession{}, err
	}
	return state, session, nil
}

var _ workstate.SkillSessionReader = (*Store)(nil)

// ApplySkillCompletion consumes attempt-scoped staged metadata in the same transaction as the trusted terminal report.
// A replay of the report returns the existing command receipt and never applies the pending transition again.
func (s *Store) ApplySkillCompletion(
	ctx context.Context, workID, commandID, fingerprint, executionRequestID string, fn workstate.SkillTransition,
) (workstate.Receipt, work.State, error) {
	if workID == "" || commandID == "" || executionRequestID == "" || fn == nil {
		return workstate.Receipt{}, work.State{}, errors.New("worksqlite: skill completion needs work, command, attempt, and transition")
	}
	if err := ctx.Err(); err != nil {
		return workstate.Receipt{}, work.State{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return workstate.Receipt{}, work.State{}, fmt.Errorf("begin participant skill completion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	stored, found, err := readReceipt(ctx, tx, workID, commandID)
	if err != nil {
		return workstate.Receipt{}, work.State{}, err
	}
	state, registered, err := loadState(ctx, tx, workID)
	if err != nil {
		return workstate.Receipt{}, work.State{}, err
	}
	if found {
		result, err := replayStep(stored, fingerprint, state, registered)
		return result.receipt, result.state, err
	}
	if !registered {
		return workstate.Receipt{}, work.State{}, workstate.ErrUnknownWork
	}
	session, err := loadSkillSession(ctx, tx, workID, executionRequestID)
	if err != nil {
		return workstate.Receipt{}, state, err
	}
	if err := addPriorSkillCoverage(ctx, tx, workID, executionRequestID, &session); err != nil {
		return workstate.Receipt{}, state, err
	}
	if err := readProjectConditions(ctx, tx, state); err != nil {
		return workstate.Receipt{}, state, err
	}
	next, events, outgoing, nextSession, _, runErr := fn(state, session)
	if runErr != nil {
		return workstate.Receipt{}, state, fmt.Errorf("participant skill completion: %w", runErr)
	}
	if err := checkNext(workID, state, next, events, outgoing); err != nil {
		return workstate.Receipt{}, state, err
	}
	var payload []byte
	if len(events) > 0 {
		payload, err = encodeChanges(changedPayload(state, registered, next))
		if err != nil {
			return workstate.Receipt{}, state, err
		}
	}
	now := s.clock.Now()
	change, err := writeCommand(ctx, tx, workID, state, registered, next, events, outgoing, payload, now)
	if err != nil {
		return workstate.Receipt{}, state, err
	}
	if err := insertReceipt(ctx, tx, workstate.Receipt{
		WorkID: workID, CommandID: commandID, Fingerprint: fingerprint, Applied: true, At: now,
		FirstSeq: firstSeq(events), LastSeq: lastSeq(events),
	}); err != nil {
		return workstate.Receipt{}, state, err
	}
	if err := updateSkillCoverageOutcomes(next, executionRequestID, &nextSession); err != nil {
		return workstate.Receipt{}, state, err
	}
	if err := storeSkillSession(ctx, tx, workID, executionRequestID, nextSession); err != nil {
		return workstate.Receipt{}, state, err
	}
	if err := ctx.Err(); err != nil {
		return workstate.Receipt{}, state, err
	}
	if err := s.commitWithResultGuard(ctx, tx, workID, change); err != nil {
		return workstate.Receipt{}, work.State{}, fmt.Errorf("commit participant skill completion: %w", err)
	}
	return workstate.Receipt{
		WorkID: workID, CommandID: commandID, Fingerprint: fingerprint, Applied: true, At: now,
		FirstSeq: firstSeq(events), LastSeq: lastSeq(events),
	}, next, nil
}

func loadSkillSession(ctx context.Context, q querier, workID, executionRequestID string) (workstate.SkillSession, error) {
	var raw []byte
	err := q.QueryRowContext(ctx, selectSkillSessionSQL, workID, executionRequestID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return workstate.SkillSession{}, nil
	}
	if err != nil {
		return workstate.SkillSession{}, fmt.Errorf("read participant skill session: %w", err)
	}
	var session workstate.SkillSession
	if err := json.Unmarshal(raw, &session); err != nil {
		return workstate.SkillSession{}, fmt.Errorf("decode participant skill session: %w", err)
	}
	return session, nil
}

func addPriorSkillCoverage(ctx context.Context, tx *sql.Tx, workID, executionRequestID string, session *workstate.SkillSession) error {
	rows, err := tx.QueryContext(ctx, selectSkillSessionsSQL, workID, workID, executionRequestID)
	if err != nil {
		return fmt.Errorf("read participant skill coverage: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var executionRequestID, participantID, outcome string
		var raw []byte
		if err := rows.Scan(&executionRequestID, &participantID, &outcome, &raw); err != nil {
			return fmt.Errorf("scan participant skill coverage: %w", err)
		}
		if len(raw) > maxStoredSkillSessionBytes {
			return errors.New("worksqlite: participant skill session exceeds its storage bound")
		}
		var prior workstate.SkillSession
		if err := json.Unmarshal(raw, &prior); err != nil {
			return fmt.Errorf("decode prior participant skill coverage: %w", err)
		}
		for _, coverage := range prior.Coverage {
			coverage.ExecutionRequestID = executionRequestID
			coverage.ParticipantID = participantID
			coverage.Outcome = outcome
			session.PriorCoverage = append(session.PriorCoverage, coverage)
		}
		for _, receipt := range append(prior.Calls, prior.Notices...) {
			session.PriorCalls = append(session.PriorCalls, workstate.SkillPriorCall{
				ExecutionRequestID: executionRequestID, ParticipantID: participantID, Outcome: outcome, Receipt: receipt,
			})
			if len(session.PriorCalls) > 128 {
				session.PriorCalls = append([]workstate.SkillPriorCall(nil), session.PriorCalls[len(session.PriorCalls)-128:]...)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read participant skill coverage: %w", err)
	}
	return nil
}

func marshalSkillSession(next, _ workstate.SkillSession, requestID, fingerprint string, response []byte) ([]byte, error) {
	next.Calls = append(append([]workstate.SkillCallReceipt(nil), next.Calls...), workstate.SkillCallReceipt{
		RequestID: requestID, Fingerprint: fingerprint, Response: append(json.RawMessage(nil), response...),
	})
	next.PriorCoverage = nil
	next.PriorCalls = nil
	raw, err := json.Marshal(next)
	if err != nil {
		return nil, fmt.Errorf("encode participant skill session: %w", err)
	}
	if len(raw) > maxStoredSkillSessionBytes {
		return nil, errors.New("worksqlite: participant skill session exceeds its storage bound")
	}
	return raw, nil
}

func storeSkillSession(ctx context.Context, tx *sql.Tx, workID, executionRequestID string, session workstate.SkillSession) error {
	session.PriorCoverage = nil
	session.PriorCalls = nil
	raw, err := json.Marshal(session)
	if err != nil {
		return fmt.Errorf("encode participant skill session: %w", err)
	}
	if len(raw) > maxStoredSkillSessionBytes {
		return errors.New("worksqlite: participant skill session exceeds its storage bound")
	}
	if _, err := tx.ExecContext(ctx, upsertSkillSessionSQL, workID, executionRequestID, raw); err != nil {
		return fmt.Errorf("write participant skill session: %w", err)
	}
	return nil
}

func writeSkillTransition(ctx context.Context, tx *sql.Tx, store *Store, workID, executionRequestID string, prev, next work.State, events []work.Event, outgoing []work.Outgoing, session []byte) (workChange, error) {
	var payload []byte
	if len(events) > 0 {
		raw, err := encodeChanges(changedPayload(prev, true, next))
		if err != nil {
			return noWorkChange, err
		}
		payload = raw
	}
	change, err := writeCommand(ctx, tx, workID, prev, true, next, events, outgoing, payload, store.clock.Now())
	if err != nil {
		return noWorkChange, err
	}
	if _, err := tx.ExecContext(ctx, upsertSkillSessionSQL, workID, executionRequestID, session); err != nil {
		return noWorkChange, fmt.Errorf("write participant skill session: %w", err)
	}
	return change, nil
}

func updateSkillCoverageOutcomes(state work.State, executionRequestID string, session *workstate.SkillSession) error {
	for i := range session.Coverage {
		if session.Coverage[i].ExecutionRequestID != "" && session.Coverage[i].ExecutionRequestID != executionRequestID {
			continue
		}
		for _, attempt := range state.Attempts {
			if attempt.ExecutionRequestID == executionRequestID {
				session.Coverage[i].ExecutionRequestID = executionRequestID
				session.Coverage[i].ParticipantID = attempt.ParticipantID
				session.Coverage[i].Outcome = string(attempt.Outcome)
				break
			}
		}
	}
	return nil
}

func firstSeq(events []work.Event) int64 {
	if len(events) == 0 {
		return 0
	}
	return events[0].Seq
}

func lastSeq(events []work.Event) int64 {
	if len(events) == 0 {
		return 0
	}
	return events[len(events)-1].Seq
}

// ReadSkillReceipts reads exact request matches using the current attempt's stored participant identity. Seventeen
// matches are enough to distinguish a unique outcome from ambiguity while bounding the response and memory.
func (s *Store) ReadSkillReceipts(ctx context.Context, workID, executionID, requestID, receiptID string) ([]workstate.SkillPriorCall, error) {
	rows, err := s.db.QueryContext(ctx, selectExactSkillReceiptsSQL, workID, workID, executionID, requestID, receiptID, receiptID)
	if err != nil {
		return nil, fmt.Errorf("read exact participant receipts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var matches []workstate.SkillPriorCall
	for rows.Next() {
		var match workstate.SkillPriorCall
		var raw []byte
		if err := rows.Scan(&match.ExecutionRequestID, &match.ParticipantID, &match.Outcome, &raw); err != nil {
			return nil, err
		}
		match.Receipt = workstate.SkillCallReceipt{RequestID: requestID, Response: append(json.RawMessage(nil), raw...)}
		matches = append(matches, match)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return matches, nil
}
