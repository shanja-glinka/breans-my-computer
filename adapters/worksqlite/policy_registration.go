package worksqlite

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type policyRegistration struct {
	Revision string
	Change   workstate.ServicePolicyChange
	Digest   string
	// RefusalCode is set only for a terminal refusal; it keeps scheduling gated until recovery.
	RefusalCode string
	// History keeps each confirmed or refused outcome after a corrected request replaces this record.
	History []workstate.ServicePolicyRegistration
	// LimitHistory keeps the service limits inherited by each explicit policy command before its ACK replaces them.
	// These local-only values are deliberately absent from projection events and never alter their digests.
	LimitHistory []work.Limits `json:",omitempty"`
}

// ApplyPolicyRegistration commits policy metadata with its ordinary command receipt and registration outbox.
func (s *Store) ApplyPolicyRegistration(ctx context.Context, workID, commandID, fingerprint, expectedCurrentRevision, revision string, change workstate.ServicePolicyChange, fn workstate.Transition) (workstate.Receipt, work.State, error) {
	if expectedCurrentRevision == "" || revision == "" || change.PreviousRevision == revision {
		return workstate.Receipt{}, work.State{}, errors.New("worksqlite: policy registration revisions are incomplete or equal")
	}
	hook := &folderHook{guard: func(_ context.Context, _ workstate.PolicyRevisionHistoryReader, queued bool) error {
		if queued {
			return errors.New("worksqlite: previous registration is still queued")
		}
		return nil
	}}
	return s.applyWithHook(ctx, workID, commandID, fingerprint, fn, hook, func(ctx context.Context, tx *sql.Tx, applied step) error {
		previous, err := readPolicyRegistration(ctx, tx, workID)
		if errors.Is(err, sql.ErrNoRows) {
			previous = policyRegistration{}
		} else if err != nil {
			return err
		}
		if expectedCurrentRevision != change.PreviousRevision {
			if previous.Revision != expectedCurrentRevision || previous.RefusalCode == "" || previous.Digest != "" {
				return errors.New("worksqlite: policy recovery requires a durable final refusal of the current local revision")
			}
		} else if previous.Revision == expectedCurrentRevision && previous.RefusalCode != "" {
			return errors.New("worksqlite: policy recovery must name the authoritative Core predecessor")
		}
		next := policyRegistration{
			Revision: revision, Change: change, History: previous.History,
			LimitHistory: append(previous.LimitHistory, applied.state.Work.Limits),
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, `UPDATE works SET policy_registration = ? WHERE id = ? AND config_revision = ?`, string(raw), workID, revision)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return fmt.Errorf("worksqlite: policy registration changed %d works", n)
		}
		return nil
	})
}

func readPolicyRegistration(ctx context.Context, q querier, workID string) (policyRegistration, error) {
	var raw string
	if err := q.QueryRowContext(ctx, `SELECT policy_registration FROM works WHERE id = ?`, workID).Scan(&raw); err != nil {
		return policyRegistration{}, err
	}
	var p policyRegistration
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			return p, err
		}
	}
	return p, nil
}

// PolicyRegistration returns the durable request only for the configuration revision that carries it.
func (s *Store) PolicyRegistration(ctx context.Context, workID, revision string) (workstate.ServicePolicyRegistration, bool, error) {
	p, err := readPolicyRegistration(ctx, s.db, workID)
	if errors.Is(err, sql.ErrNoRows) {
		return workstate.ServicePolicyRegistration{}, false, nil
	}
	return workstate.ServicePolicyRegistration{Revision: p.Revision, Change: p.Change, Digest: p.Digest, RefusalCode: p.RefusalCode}, err == nil && p.Revision == revision, err
}

// LatestPolicyRegistration returns the newest explicit policy request, including when the Work later advances to an assembly revision.
func (s *Store) LatestPolicyRegistration(ctx context.Context, workID string) (workstate.ServicePolicyRegistration, bool, error) {
	p, err := readPolicyRegistration(ctx, s.db, workID)
	if errors.Is(err, sql.ErrNoRows) {
		return workstate.ServicePolicyRegistration{}, false, nil
	}
	return workstate.ServicePolicyRegistration{Revision: p.Revision, Change: p.Change, Digest: p.Digest, RefusalCode: p.RefusalCode}, err == nil && p.Revision != "", err
}

// PolicyRegistrationHistory returns confirmed and refused outcomes in the order they occurred, including after a corrected request replaces the current one.
func (s *Store) PolicyRegistrationHistory(ctx context.Context, workID string) ([]workstate.ServicePolicyRegistration, error) {
	return policyRegistrationHistory(ctx, s.db, workID)
}

func policyRegistrationHistory(ctx context.Context, q querier, workID string) ([]workstate.ServicePolicyRegistration, error) {
	p, err := readPolicyRegistration(ctx, q, workID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	history := append([]workstate.ServicePolicyRegistration(nil), p.History...)
	current := workstate.ServicePolicyRegistration{Revision: p.Revision, Change: p.Change, Digest: p.Digest, RefusalCode: p.RefusalCode}
	if (current.Digest != "" || current.RefusalCode != "") && (len(history) == 0 || !samePolicyRegistration(history[len(history)-1], current)) {
		history = append(history, current)
	}
	return history, nil
}

// WorkConfigRevisions returns the revisions carried by durable registration and reconfiguration events, in journal order.
func (s *Store) WorkConfigRevisions(ctx context.Context, workID string) ([]string, error) {
	return workConfigRevisions(ctx, s.db, workID)
}

// RegistrationReplayLimits returns the immutable receipt and locally retained policy limits for an assembly replay.
// The caller must match the fingerprint of its complete request; historical limits alone authorize no replay.
func (s *Store) RegistrationReplayLimits(ctx context.Context, workID, commandID string) (workstate.Receipt, []work.Limits, error) {
	receipt, found, err := readReceipt(ctx, s.db, workID, commandID)
	if err != nil || !found {
		return receipt, nil, err
	}
	p, err := readPolicyRegistration(ctx, s.db, workID)
	if err != nil {
		return receipt, nil, err
	}
	// Initial assembly commands always carry zero service fields before the first Core ACK. Later commands carry
	// the then-confirmed limits, saved locally before each explicit policy change can replace them.
	return receipt, append([]work.Limits{{}}, p.LimitHistory...), nil
}

func workConfigRevisions(ctx context.Context, q querier, workID string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT payload FROM events WHERE work_id = ? AND kind IN (?, ?) AND payload <> '' ORDER BY seq`, workID, string(work.EventWorkRegistered), string(work.EventWorkReconfigured))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	type configPayload struct {
		Work *struct {
			ConfigRevision string `json:"configRevision"`
		} `json:"work"`
	}
	var revisions []string
	seen := make(map[string]struct{})
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var payload configPayload
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			return nil, fmt.Errorf("worksqlite: decode configuration revision history: %w", err)
		}
		if payload.Work == nil || payload.Work.ConfigRevision == "" {
			continue
		}
		if _, exists := seen[payload.Work.ConfigRevision]; exists {
			continue
		}
		seen[payload.Work.ConfigRevision] = struct{}{}
		revisions = append(revisions, payload.Work.ConfigRevision)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return revisions, nil
}

type policyHistoryTxReader struct{ q querier }

func (r policyHistoryTxReader) PolicyRegistrationHistory(ctx context.Context, workID string) ([]workstate.ServicePolicyRegistration, error) {
	return policyRegistrationHistory(ctx, r.q, workID)
}

func (r policyHistoryTxReader) WorkConfigRevisions(ctx context.Context, workID string) ([]string, error) {
	return workConfigRevisions(ctx, r.q, workID)
}

// ConfirmPolicyRegistration applies the limits the change named (the cooperator cap and any other positive limit) after a
// matching Core acknowledgement.
func (s *Store) ConfirmPolicyRegistration(ctx context.Context, workID, revision string, ack workstate.ServicePolicyAck) error {
	digest, err := hex.DecodeString(strings.TrimPrefix(ack.PolicyDigest, "sha256:"))
	if !strings.HasPrefix(ack.PolicyDigest, "sha256:") || err != nil || len(digest) != 32 {
		return errors.New("worksqlite: invalid policy acknowledgement digest")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	p, err := readPolicyRegistration(ctx, tx, workID)
	if err != nil {
		return err
	}
	if p.Revision != revision || !p.Change.Equal(ack.ServicePolicyChange) || p.RefusalCode != "" || (p.Digest != "" && p.Digest != ack.PolicyDigest) {
		return errors.New("worksqlite: policy acknowledgement does not match the request")
	}
	var current string
	if err := tx.QueryRowContext(ctx, `SELECT config_revision FROM works WHERE id = ?`, workID).Scan(&current); err != nil {
		return err
	}
	if current != revision {
		return errors.New("worksqlite: policy acknowledgement is stale")
	}
	if p.Digest == "" {
		p.Digest = ack.PolicyDigest
		p.History = append(p.History, workstate.ServicePolicyRegistration{Revision: p.Revision, Change: p.Change, Digest: p.Digest})
		raw, err := json.Marshal(p)
		if err != nil {
			return err
		}
		st, _, err := loadState(ctx, tx, workID)
		if err != nil {
			return err
		}
		l := ack.Apply(st.Work.Limits)
		result, err := tx.ExecContext(ctx, `UPDATE works SET inbox_turns_per_hour = ?, reconsider_min_ms = ?, reconsider_max_ms = ?, continues_per_item = ?,
provider_deferral_ms = ?, cooperator_turns_per_hour = ?, no_progress_turns = ?, ambient_turns_per_hour = ?, answer_window_ms = ?, claim_wait_ms = ?,
session_budget_tokens = ?, session_pressure_percent = ?, session_participants = ?, policy_registration = ?
WHERE id = ? AND config_revision = ?`, l.InboxTurnsPerHour, l.ReconsiderMinMs, l.ReconsiderMaxMs, l.ContinuesPerItem, l.ProviderDeferralMs,
			l.CooperatorTurnsPerHour, l.NoProgressTurns, l.AmbientTurnsPerHour, l.AnswerWindowMs, l.ClaimWaitMs, l.SessionBudgetTokens, l.SessionPressurePercent,
			sessionParticipantsColumn(l), string(raw), workID, revision)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("worksqlite: policy acknowledgement changed %d works", n)
		}
	}
	return tx.Commit()
}

// RefusePolicyRegistration records a terminal Core refusal without rewriting the queued command receipt or changing any work state.
func (s *Store) RefusePolicyRegistration(ctx context.Context, workID, revision, code string) error {
	if code == "" {
		return errors.New("worksqlite: policy refusal code is empty")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	p, err := readPolicyRegistration(ctx, tx, workID)
	if err != nil {
		return err
	}
	if p.Revision != revision || p.Digest != "" {
		return errors.New("worksqlite: policy refusal does not match an unconfirmed request")
	}
	if p.RefusalCode != "" {
		// A retry after persisting the refusal but before acknowledging the outbox keeps the first terminal result.
		return nil
	}
	p.RefusalCode = code
	p.History = append(p.History, workstate.ServicePolicyRegistration{Revision: p.Revision, Change: p.Change, RefusalCode: code})
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE works SET policy_registration = ? WHERE id = ? AND config_revision = ?`, string(raw), workID, revision)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return fmt.Errorf("worksqlite: policy refusal changed %d works", n)
	}
	return tx.Commit()
}

// PolicyRegistrationPending holds scheduling until Core confirmed the current explicit policy revision.
func (s *Store) PolicyRegistrationPending(ctx context.Context, workID, revision string) (bool, error) {
	p, err := readPolicyRegistration(ctx, s.db, workID)
	return p.Revision == revision && p.Digest == "", err
}

// samePolicyRegistration reports whether two registrations of a policy are the same: revision, change, digest and refusal.
func samePolicyRegistration(a, b workstate.ServicePolicyRegistration) bool {
	return a.Revision == b.Revision && a.Change.Equal(b.Change) && a.Digest == b.Digest && a.RefusalCode == b.RefusalCode
}
