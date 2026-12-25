package worksqlite

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/localchat"
)

// GrantLocalChat installs the owner-selected scope for one immutable roster revision.
func (s *Store) GrantLocalChat(ctx context.Context, ownerID string, grant localchat.Grant) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return fmt.Errorf("begin local chat grant: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	const member = `SELECT h.revision, h.next_seq FROM local_chats h JOIN local_chat_members m ON m.chat_id = h.id
		WHERE h.id = ? AND h.owner_id = ? AND m.agent_id = ?`
	var revision, next int64
	err = tx.QueryRowContext(ctx, member, grant.ChatID, ownerID, grant.AgentID).Scan(&revision, &next)
	if errors.Is(err, sql.ErrNoRows) {
		return localchat.ErrUnauthorized
	}
	if err != nil {
		return fmt.Errorf("check local chat grant ownership: %w", err)
	}
	for _, to := range grant.Recipients {
		if err := tx.QueryRowContext(ctx, member, grant.ChatID, ownerID, to).Scan(&revision, &next); errors.Is(err, sql.ErrNoRows) {
			return localchat.ErrUnauthorized
		} else if err != nil {
			return fmt.Errorf("check local chat recipient membership: %w", err)
		}
	}
	recipients, err := json.Marshal(grant.Recipients)
	if err != nil {
		return fmt.Errorf("encode local chat recipients: %w", err)
	}
	const update = `INSERT INTO local_chat_grants
		(chat_id, agent_id, owner_id, revision, digest, recipients, broadcast, read_history, request_recipient, after_seq, execute_own_turns, schedule_own)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (chat_id, agent_id) DO UPDATE SET
		owner_id = excluded.owner_id, revision = excluded.revision, digest = excluded.digest, recipients = excluded.recipients,
		broadcast = excluded.broadcast, read_history = excluded.read_history, request_recipient = excluded.request_recipient, after_seq = excluded.after_seq, execute_own_turns = excluded.execute_own_turns, schedule_own = excluded.schedule_own`
	if _, err := tx.ExecContext(ctx, update, grant.ChatID, grant.AgentID, ownerID, revision, grant.Digest[:],
		string(recipients), grant.Broadcast, grant.ReadHistory, grant.RequestRecipient, next-1, grant.ExecuteOwnTurns, grant.ScheduleOwn); err != nil {
		return fmt.Errorf("write local chat grant: %w", err)
	}
	return tx.Commit()
}

// RevokeLocalChat removes only the named actor's credential under the Chat's current owner.
func (s *Store) RevokeLocalChat(ctx context.Context, ownerID, chatID, agentID string) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return fmt.Errorf("begin local chat revocation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var owns bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM local_chats WHERE id = ? AND owner_id = ?)`, chatID, ownerID).Scan(&owns); err != nil {
		return fmt.Errorf("check local chat owner: %w", err)
	}
	if !owns {
		return localchat.ErrUnauthorized
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM local_chat_grants WHERE chat_id = ? AND agent_id = ?`, chatID, agentID); err != nil {
		return fmt.Errorf("revoke local chat grant: %w", err)
	}
	return tx.Commit()
}

func readLocalChatGrant(ctx context.Context, tx *sql.Tx, principal localchat.Principal) (localchat.Grant, int64, error) {
	const query = `SELECT g.digest, g.recipients, g.broadcast, g.read_history, g.request_recipient, g.after_seq, g.execute_own_turns, g.schedule_own, g.owner_id, g.revision
		FROM local_chat_grants g
		JOIN local_chats h ON h.id = g.chat_id AND h.owner_id = g.owner_id AND h.revision = g.revision
		JOIN local_chat_members m ON m.chat_id = h.id AND m.agent_id = g.agent_id
		WHERE g.chat_id = ? AND g.agent_id = ?`
	grant := localchat.Grant{Principal: principal}
	var stored []byte
	var recipients string
	var since int64
	err := tx.QueryRowContext(ctx, query, principal.ChatID, principal.AgentID).Scan(&stored, &recipients, &grant.Broadcast, &grant.ReadHistory, &grant.RequestRecipient, &since, &grant.ExecuteOwnTurns, &grant.ScheduleOwn, &grant.OwnerID, &grant.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return localchat.Grant{}, 0, localchat.ErrUnauthorized
	}
	if err != nil {
		return localchat.Grant{}, 0, fmt.Errorf("read local chat grant: %w", err)
	}
	if subtle.ConstantTimeCompare(stored, principal.Digest[:]) != 1 {
		return localchat.Grant{}, 0, localchat.ErrUnauthorized
	}
	if err := json.Unmarshal([]byte(recipients), &grant.Recipients); err != nil {
		return localchat.Grant{}, 0, fmt.Errorf("decode local chat recipients: %w", err)
	}
	return grant, since, nil
}
