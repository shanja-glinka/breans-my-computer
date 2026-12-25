package worksqlite

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

var _ workstate.AgentPostStore = (*Store)(nil)

// GrantAgentPost records a credential digest tied to the current owner, agent
// definition and Work configuration.
func (s *Store) GrantAgentPost(ctx context.Context, workID, ownerID string, grant workstate.AgentPostGrant) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return fmt.Errorf("begin agent post grant: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	st, registered, err := loadState(ctx, tx, workID)
	if err != nil {
		return err
	}
	if !registered || st.Work.OwnerID != ownerID {
		return workstate.ErrAgentPostUnauthorized
	}
	p, err := st.AgentPostParticipant(grant.ParticipantID)
	if err != nil {
		return err
	}
	if (grant.Coordinate && !st.IsLocalCooperator(p.ID)) || (grant.ExecuteOwnTasks && !st.Work.LocalOnly) {
		return workstate.ErrAgentPostUnauthorized
	}
	for _, to := range grant.Recipients {
		if _, err := st.AgentPostParticipant(to); err != nil {
			return err
		}
	}
	recipients, err := json.Marshal(grant.Recipients)
	if err != nil {
		return fmt.Errorf("encode agent post recipients: %w", err)
	}
	const query = `INSERT INTO agent_post_grants (work_id, participant_id, agent_id, owner_id, config_revision, digest, recipients, broadcast, wake_recipient_id, read_inbox, inbox_after_seq, coordinate, create_agents, create_works, execute_own_tasks, schedule_own, invite_agents, read_own_profile, create_chats)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (work_id, participant_id) DO UPDATE SET
		    agent_id = excluded.agent_id, owner_id = excluded.owner_id, config_revision = excluded.config_revision,
		    digest = excluded.digest, recipients = excluded.recipients, broadcast = excluded.broadcast,
		    wake_recipient_id = excluded.wake_recipient_id, read_inbox = excluded.read_inbox,
		    inbox_after_seq = excluded.inbox_after_seq, coordinate = excluded.coordinate,
		    create_agents = excluded.create_agents, create_works = excluded.create_works, execute_own_tasks = excluded.execute_own_tasks,
		    schedule_own = excluded.schedule_own, invite_agents = excluded.invite_agents, read_own_profile = excluded.read_own_profile, create_chats = excluded.create_chats`
	if _, err := tx.ExecContext(ctx, query, workID, p.ID, p.AgentID, ownerID, st.Work.ConfigRevision, grant.Digest[:], string(recipients), grant.Broadcast, grant.WakeRecipient, grant.ReadInbox, max(0, st.NextSeq-1), grant.Coordinate, grant.CreateAgents, grant.CreateWorks, grant.ExecuteOwnTasks, grant.ScheduleOwn, grant.InviteAgents, grant.ReadOwnProfile, grant.CreateChats); err != nil {
		return fmt.Errorf("save agent post grant: %w", err)
	}
	return tx.Commit()
}

// RevokeAgentPost removes a posting credential only while the caller owns the work.
func (s *Store) RevokeAgentPost(ctx context.Context, workID, ownerID, participantID string) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return fmt.Errorf("begin agent post revocation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var owns bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM works WHERE id = ? AND owner_id = ?)`, workID, ownerID).Scan(&owns); err != nil {
		return fmt.Errorf("read owner of agent post grant: %w", err)
	}
	if !owns {
		return workstate.ErrAgentPostUnauthorized
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM agent_post_grants WHERE work_id = ? AND participant_id = ?`, workID, participantID); err != nil {
		return fmt.Errorf("revoke agent post grant: %w", err)
	}
	return tx.Commit()
}

// ApplyAgentPost checks the current grant before looking up or writing a receipt.
// The same SQLite transaction serializes successful posts and replays with
// revocation and configuration changes.
func (s *Store) ApplyAgentPost(ctx context.Context, workID, participantID string, digest [32]byte,
	prepare func(workstate.AgentPostGrant) (string, string, workstate.Transition, error),
) (workstate.Receipt, work.State, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return workstate.Receipt{}, work.State{}, fmt.Errorf("begin agent post: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	grant, err := readAgentPostGrant(ctx, tx, workID, participantID, digest)
	if err != nil {
		return workstate.Receipt{}, work.State{}, err
	}
	commandID, fingerprint, fn, err := prepare(grant)
	if err != nil {
		return workstate.Receipt{}, work.State{}, err
	}
	result, err := s.applyInTx(ctx, tx, workID, commandID, fingerprint, fn, nil, nil)
	if err != nil {
		return workstate.Receipt{}, work.State{}, err
	}
	if result.write {
		if err := ctx.Err(); err != nil {
			return workstate.Receipt{}, work.State{}, err
		}
		if err := s.commitWork(tx, result.change); err != nil {
			return workstate.Receipt{}, work.State{}, fmt.Errorf("commit agent post: %w", err)
		}
	}
	return result.receipt, result.state, result.refusal
}

// ReadAgentInbox returns a page of messages addressed to the credential's agent
// from the same database snapshot in which the current grant was checked.
func (s *Store) ReadAgentInbox(ctx context.Context, workID, participantID string, digest [32]byte, after int64, limit int) ([]work.PeerMessage, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin agent inbox read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	grant, err := readAgentPostGrant(ctx, tx, workID, participantID, digest)
	if err != nil {
		return nil, err
	}
	if !grant.ReadInbox {
		return nil, workstate.ErrAgentPostUnauthorized
	}
	const query = `SELECT id, from_id, to_id, kind, text, item_id, reply_to, question_id, seq, for_answer, service_action, service_params
		FROM peer_messages WHERE work_id = ? AND to_id = ? AND seq > ? ORDER BY seq, id LIMIT ?`
	return queryAll(ctx, tx, query, scanPeerMessage, workID, grant.ParticipantID, max(after, grant.InboxAfter), limit)
}

func readAgentPostGrant(ctx context.Context, tx *sql.Tx, workID, participantID string, digest [32]byte) (workstate.AgentPostGrant, error) {
	const query = `SELECT g.agent_id, g.owner_id, g.digest, g.recipients, g.broadcast, g.wake_recipient_id, g.read_inbox, g.inbox_after_seq, g.coordinate, g.create_agents, g.create_works, g.execute_own_tasks, g.schedule_own, g.invite_agents, g.read_own_profile, g.create_chats
		FROM agent_post_grants AS g
		JOIN works AS w ON w.id = g.work_id AND w.owner_id = g.owner_id AND w.config_revision = g.config_revision
		JOIN participants AS p ON p.work_id = g.work_id AND p.id = g.participant_id AND p.agent_id = g.agent_id
		WHERE g.work_id = ? AND g.participant_id = ?`
	grant := workstate.AgentPostGrant{ParticipantID: participantID}
	var stored []byte
	var recipients string
	err := tx.QueryRowContext(ctx, query, workID, participantID).Scan(&grant.AgentID, &grant.OwnerID, &stored, &recipients, &grant.Broadcast, &grant.WakeRecipient, &grant.ReadInbox, &grant.InboxAfter, &grant.Coordinate, &grant.CreateAgents, &grant.CreateWorks, &grant.ExecuteOwnTasks, &grant.ScheduleOwn, &grant.InviteAgents, &grant.ReadOwnProfile, &grant.CreateChats)
	if errors.Is(err, sql.ErrNoRows) {
		return workstate.AgentPostGrant{}, workstate.ErrAgentPostUnauthorized
	}
	if err != nil {
		return workstate.AgentPostGrant{}, fmt.Errorf("read agent post grant: %w", err)
	}
	if subtle.ConstantTimeCompare(stored, digest[:]) != 1 {
		return workstate.AgentPostGrant{}, workstate.ErrAgentPostUnauthorized
	}
	if err := json.Unmarshal([]byte(recipients), &grant.Recipients); err != nil {
		return workstate.AgentPostGrant{}, fmt.Errorf("decode agent post recipients: %w", err)
	}
	return grant, nil
}
