package worksqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// ApplyLocalFactory checks the current factory grant, replays a stable request
// and checks its creation budget before writing anything. Local Work state and
// the factory receipt commit together.
func (s *Store) ApplyLocalFactory(ctx context.Context, sourceWorkID, participantID, commandID string, digest [32]byte,
	prepare func(workstate.AgentPostGrant) (workstate.LocalFactoryDraft, error),
) (workstate.LocalFactoryReceipt, error) {
	var receipt workstate.LocalFactoryReceipt
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return receipt, fmt.Errorf("begin local factory: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	grant, err := readAgentPostGrant(ctx, tx, sourceWorkID, participantID, digest)
	if err != nil {
		return receipt, err
	}
	draft, err := prepare(grant)
	if err != nil {
		return receipt, err
	}
	var limit int
	switch draft.Kind {
	case workstate.FactoryAgent:
		limit = grant.CreateAgents
	case workstate.FactoryWork:
		limit = grant.CreateWorks
	case workstate.FactoryInvite:
		limit = grant.InviteAgents
	}
	if limit <= 0 {
		return receipt, workstate.ErrAgentPostUnauthorized
	}
	key := []any{sourceWorkID, grant.OwnerID, grant.ParticipantID, grant.AgentID, commandID}
	if replay, found, err := readLocalCreation(ctx, tx, key, draft); found || err != nil {
		return replay, err
	}
	var stoppedSeq int64
	if err := tx.QueryRowContext(ctx, `SELECT stopped_seq FROM works WHERE id = ?`, sourceWorkID).Scan(&stoppedSeq); err != nil {
		return receipt, fmt.Errorf("read local factory source lifecycle: %w", err)
	}
	if stoppedSeq > 0 {
		return receipt, fmt.Errorf("%w: a stopped Work cannot create or invite local agents", work.ErrInvalidTransition)
	}
	if err := checkLocalFactoryBudget(ctx, tx, sourceWorkID, grant, draft.Kind, limit); err != nil {
		return receipt, err
	}
	now := s.clock.Now()
	var change workChange
	switch draft.Kind {
	case workstate.FactoryAgent:
		if err := recordLocalAgent(ctx, tx, sourceWorkID, grant, draft); err != nil {
			return receipt, err
		}
	case workstate.FactoryWork:
		if err := checkLocalWorkCreationAdmission(ctx, tx, grant.OwnerID, now.Add(-workstate.LocalWorkCreationWindow).UnixMilli()); err != nil {
			return receipt, err
		}
		change, err = s.createLocalWork(ctx, tx, sourceWorkID, grant, draft)
		if err != nil {
			return receipt, err
		}
	case workstate.FactoryInvite:
		change, err = s.inviteLocalAgent(ctx, tx, sourceWorkID, grant, draft)
		if err != nil {
			return receipt, err
		}
	}
	const insert = `INSERT INTO local_factory_receipts
		(source_work_id, owner_id, participant_id, agent_id, command_id, kind, fingerprint, created_id, target_revision, created_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	if _, err := tx.ExecContext(ctx, insert, append(key, draft.Kind, draft.Fingerprint, draft.ID, draft.Invite.Revision, now.UnixMilli())...); err != nil {
		return receipt, fmt.Errorf("write local creation receipt: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return receipt, err
	}
	if err := s.commitWork(tx, change); err != nil {
		return receipt, fmt.Errorf("commit local factory: %w", err)
	}
	return workstate.LocalFactoryReceipt{ID: draft.ID, ConfigRevision: draft.Invite.Revision}, nil
}

func readLocalCreation(ctx context.Context, tx *sql.Tx, key []any, draft workstate.LocalFactoryDraft) (workstate.LocalFactoryReceipt, bool, error) {
	const query = `SELECT kind, fingerprint, created_id, target_revision FROM local_factory_receipts
		WHERE source_work_id = ? AND owner_id = ? AND participant_id = ? AND agent_id = ? AND command_id = ?`
	var storedKind, fingerprint, id, revision string
	err := tx.QueryRowContext(ctx, query, key...).Scan(&storedKind, &fingerprint, &id, &revision)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return workstate.LocalFactoryReceipt{}, false, nil
	case err != nil:
		return workstate.LocalFactoryReceipt{}, false, fmt.Errorf("read local creation receipt: %w", err)
	case storedKind != string(draft.Kind) || fingerprint != draft.Fingerprint:
		return workstate.LocalFactoryReceipt{}, true, workstate.ErrFingerprintMismatch
	default:
		return workstate.LocalFactoryReceipt{ID: id, ConfigRevision: revision, Replayed: true}, true, nil
	}
}

func checkLocalFactoryBudget(ctx context.Context, tx *sql.Tx, sourceWorkID string, grant workstate.AgentPostGrant, kind workstate.LocalFactoryKind, limit int) error {
	const query = `SELECT COUNT(*) FROM local_factory_receipts
		WHERE source_work_id = ? AND owner_id = ? AND participant_id = ? AND kind = ?`
	var count int
	// This count crosses credential and Work revisions. A reassignment of the
	// old participant's ID to a new agent keeps the budget, but not its receipts.
	if err := tx.QueryRowContext(ctx, query, sourceWorkID, grant.OwnerID, grant.ParticipantID, kind).Scan(&count); err != nil {
		return fmt.Errorf("read local factory budget: %w", err)
	}
	if count >= limit {
		return workstate.ErrLocalFactoryLimit
	}
	return nil
}

const localInstallationWorkCreationLimit = 2 * workstate.LocalWorkCreationsPerOwner

// The store is one installation. Limit the count even if a trusted owner
// imports many distinct owner identities and factory grants into it.
func checkLocalWorkCreationAdmission(ctx context.Context, tx *sql.Tx, ownerID string, since int64) error {
	const query = `SELECT count(*), count(*) FILTER (WHERE owner_id = ?) FROM (
		SELECT owner_id FROM local_factory_receipts
		WHERE kind = 'work' AND created_at_ms > 0 AND created_at_ms > ? LIMIT ?
	)`
	var installed, owned int
	if err := tx.QueryRowContext(ctx, query, ownerID, since, localInstallationWorkCreationLimit).Scan(&installed, &owned); err != nil {
		return fmt.Errorf("count recently created local Works: %w", err)
	}
	if installed >= localInstallationWorkCreationLimit || owned >= workstate.LocalWorkCreationsPerOwner {
		return workstate.ErrLocalFactoryLimit
	}
	return nil
}

func recordLocalAgent(ctx context.Context, tx *sql.Tx, sourceWorkID string, grant workstate.AgentPostGrant, draft workstate.LocalFactoryDraft) error {
	const insert = `INSERT INTO local_agent_definitions
		(id, source_work_id, owner_id, creator_participant_id, creator_agent_id, name, instructions)
		VALUES (?, ?, ?, ?, ?, ?, ?)`
	if _, err := tx.ExecContext(ctx, insert, draft.ID, sourceWorkID, grant.OwnerID, grant.ParticipantID, grant.AgentID, draft.Name, draft.Instructions); err != nil {
		return fmt.Errorf("create local agent definition: %w", err)
	}
	return nil
}

func (s *Store) createLocalWork(ctx context.Context, tx *sql.Tx, sourceWorkID string, grant workstate.AgentPostGrant, draft workstate.LocalFactoryDraft) (workChange, error) {
	cfg := draft.Work
	if cfg.ID != draft.ID || cfg.OwnerID != grant.OwnerID || !cfg.LocalOnly || cfg.LocalCooperatorID != "" {
		return noWorkChange, fmt.Errorf("%w: local factory only creates its owner's local Work without a designated cooperator", work.ErrForbidden)
	}
	if err := verifyLocalTeam(ctx, tx, sourceWorkID, grant, cfg.Participants); err != nil {
		return noWorkChange, err
	}
	const existsQuery = `SELECT EXISTS (SELECT 1 FROM works WHERE id = ?)`
	var exists bool
	if err := tx.QueryRowContext(ctx, existsQuery, cfg.ID).Scan(&exists); err != nil {
		return noWorkChange, fmt.Errorf("check local Work identity: %w", err)
	}
	if exists {
		return noWorkChange, fmt.Errorf("%w: the local Work identity is in use", work.ErrConflict)
	}
	ref := draft.ID
	out, err := s.applyInTx(ctx, tx, cfg.ID, ref, draft.Fingerprint, func(current work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return current.RegisterWork(work.RegisterWorkInput{CommandRef: ref, Origin: threadcore.OriginAgent, Work: cfg})
	}, nil, nil)
	if err != nil {
		return noWorkChange, err
	}
	return out.change, out.refusal
}

func verifyLocalTeam(ctx context.Context, tx *sql.Tx, sourceWorkID string, grant workstate.AgentPostGrant, members []work.Participant) error {
	const query = `SELECT EXISTS (SELECT 1 FROM local_agent_definitions
			WHERE id = ? AND source_work_id = ? AND owner_id = ? AND creator_participant_id = ? AND creator_agent_id = ?)`
	for _, p := range members {
		var owns bool
		if err := tx.QueryRowContext(ctx, query, p.AgentID, sourceWorkID, grant.OwnerID, grant.ParticipantID, grant.AgentID).Scan(&owns); err != nil {
			return fmt.Errorf("read local agent ownership: %w", err)
		}
		if !owns {
			return workstate.ErrAgentPostUnauthorized
		}
	}
	return nil
}

// ReadOwnProfile uses the credential's exact registered agent and owner, so no profile ID comes from the caller.
func (s *Store) ReadOwnProfile(ctx context.Context, workID, participantID string, digest [32]byte) (workstate.LocalAgentProfile, error) {
	var profile workstate.LocalAgentProfile
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return profile, fmt.Errorf("begin local agent profile read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	grant, err := readAgentPostGrant(ctx, tx, workID, participantID, digest)
	if err != nil {
		return profile, err
	}
	if !grant.ReadOwnProfile {
		return profile, workstate.ErrAgentPostUnauthorized
	}
	const query = `SELECT id, name, instructions FROM local_agent_definitions WHERE id = ? AND owner_id = ?`
	err = tx.QueryRowContext(ctx, query, grant.AgentID, grant.OwnerID).Scan(&profile.AgentID, &profile.Name, &profile.Instructions)
	if errors.Is(err, sql.ErrNoRows) {
		return workstate.LocalAgentProfile{}, work.ErrNotFound
	}
	if err != nil {
		return workstate.LocalAgentProfile{}, fmt.Errorf("read local agent definition: %w", err)
	}
	return profile, nil
}
