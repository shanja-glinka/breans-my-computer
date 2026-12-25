package worksqlite

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/localchat"
)

// PostLocalChat records a message, exact deliveries and an optional ready recipient turn together.
func (s *Store) PostLocalChat(ctx context.Context, actor localchat.Principal, commandID string, post localchat.Post) (localchat.Receipt, error) {
	var receipt localchat.Receipt
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return receipt, fmt.Errorf("begin local chat post: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	grant, after, err := readLocalChatGrant(ctx, tx, actor)
	if err != nil {
		return receipt, err
	}
	recipients, err := localChatRecipients(grant, post)
	if err != nil {
		return receipt, err
	}
	fp, err := localChatDigest(struct {
		Post       localchat.Post
		Recipients []string
	}{Post: post, Recipients: recipients})
	if err != nil {
		return receipt, err
	}
	if old, found, err := readLocalChatReceipt(ctx, tx, actor, commandID, fp, after); found || err != nil {
		return old, err
	}
	receipt.Seq, err = reserveLocalChatSeq(ctx, tx, actor.ChatID)
	if err != nil {
		return localchat.Receipt{}, err
	}
	if post.Request {
		receipt.TurnID = fmt.Sprintf("%s-turn-%d", actor.ChatID, receipt.Seq)
	}
	if err := insertLocalChatPost(ctx, tx, actor, commandID, fp, receipt, post, recipients, s.clock.Now().UnixMilli()); err != nil {
		return localchat.Receipt{}, err
	}
	if err := tx.Commit(); err != nil {
		return localchat.Receipt{}, fmt.Errorf("commit local chat post: %w", err)
	}
	return receipt, nil
}

func localChatRecipients(grant localchat.Grant, post localchat.Post) ([]string, error) {
	if post.Broadcast {
		if !grant.Broadcast || len(grant.Recipients) == 0 {
			return nil, localchat.ErrUnauthorized
		}
		return grant.Recipients, nil
	}
	if !slices.Contains(grant.Recipients, post.RecipientID) || (post.Request && grant.RequestRecipient != post.RecipientID) {
		return nil, localchat.ErrUnauthorized
	}
	return []string{post.RecipientID}, nil
}

func readLocalChatReceipt(ctx context.Context, tx *sql.Tx, actor localchat.Principal, commandID string, fp [32]byte, after int64) (localchat.Receipt, bool, error) {
	const query = `SELECT seq, turn_id, fingerprint FROM local_chat_messages WHERE chat_id = ? AND sender_id = ? AND command_id = ?`
	var out localchat.Receipt
	var stored []byte
	err := tx.QueryRowContext(ctx, query, actor.ChatID, actor.AgentID, commandID).Scan(&out.Seq, &out.TurnID, &stored)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return out, false, nil
	case err != nil:
		return out, false, fmt.Errorf("read local chat post receipt: %w", err)
	case out.Seq <= after:
		return localchat.Receipt{}, true, localchat.ErrUnauthorized
	case !bytes.Equal(stored, fp[:]):
		return localchat.Receipt{}, true, localchat.ErrConflict
	default:
		out.Replayed = true
		return out, true, nil
	}
}

func insertLocalChatPost(ctx context.Context, tx *sql.Tx, actor localchat.Principal, commandID string, fp [32]byte, receipt localchat.Receipt, post localchat.Post, recipients []string, nowMS int64) error {
	const record = `INSERT INTO local_chat_messages (chat_id, seq, sender_id, command_id, fingerprint, text, broadcast, request, turn_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
	if _, err := tx.ExecContext(ctx, record, actor.ChatID, receipt.Seq, actor.AgentID, commandID, fp[:], post.Text, post.Broadcast, post.Request, receipt.TurnID); err != nil {
		return fmt.Errorf("record local chat post: %w", err)
	}
	for _, to := range recipients {
		if _, err := tx.ExecContext(ctx, `INSERT INTO local_chat_delivery (chat_id, seq, agent_id) VALUES (?, ?, ?)`, actor.ChatID, receipt.Seq, to); err != nil {
			return fmt.Errorf("record local chat delivery: %w", err)
		}
	}
	if post.Request {
		if _, err := tx.ExecContext(ctx, `INSERT INTO local_chat_ready_turns
			(id, chat_id, agent_id, request_seq, revision, kind, goal, reply_to_agent, created_at_ms)
			VALUES (?, ?, ?, ?, (SELECT revision FROM local_chats WHERE id = ?), 'request', ?, ?, ?)`,
			receipt.TurnID, actor.ChatID, post.RecipientID, receipt.Seq, actor.ChatID, post.Text, actor.AgentID, nowMS); err != nil {
			return fmt.Errorf("record ready local chat turn: %w", err)
		}
	}
	return nil
}

func reserveLocalChatSeq(ctx context.Context, tx *sql.Tx, chatID string) (int64, error) {
	var seq int64
	if err := tx.QueryRowContext(ctx, `UPDATE local_chats SET next_seq = next_seq + 1 WHERE id = ? RETURNING next_seq - 1`, chatID).Scan(&seq); err != nil {
		return 0, fmt.Errorf("reserve local chat sequence: %w", err)
	}
	return seq, nil
}

// ReadLocalChat returns a page of the authorized member's own and addressed posts.
func (s *Store) ReadLocalChat(ctx context.Context, actor localchat.Principal, after int64, limit int) ([]localchat.Message, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin local chat history read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	grant, since, err := readLocalChatGrant(ctx, tx, actor)
	if err != nil {
		return nil, err
	}
	if !grant.ReadHistory {
		return nil, localchat.ErrUnauthorized
	}
	const query = `SELECT m.seq, m.sender_id, m.text, m.broadcast, m.request, COALESCE(t.id, '')
		FROM local_chat_messages m
		LEFT JOIN local_chat_ready_turns t ON t.chat_id = m.chat_id AND t.request_seq = m.seq AND t.agent_id = ?
			AND t.revision = (SELECT revision FROM local_chats WHERE id = m.chat_id)
		WHERE m.chat_id = ? AND m.seq > ? AND (m.sender_id = ? OR EXISTS (
			SELECT 1 FROM local_chat_delivery d WHERE d.chat_id = m.chat_id AND d.seq = m.seq AND d.agent_id = ?))
		ORDER BY m.seq LIMIT ?`
	return queryAll(ctx, tx, query, func(rows *sql.Rows) (localchat.Message, error) {
		var m localchat.Message
		err := rows.Scan(&m.Seq, &m.SenderID, &m.Text, &m.Broadcast, &m.Request, &m.TurnID)
		return m, err
	}, actor.AgentID, actor.ChatID, max(after, since), actor.AgentID, actor.AgentID, limit)
}
