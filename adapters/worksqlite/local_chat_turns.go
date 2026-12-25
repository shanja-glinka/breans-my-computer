package worksqlite

import (
	"bytes"
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/localchat"
)

type storedChatTurn struct {
	kind, goal, replyTo, state, leaseID string
	leaseUntil                          int64
	leaseDigest                         []byte
}

type localChatTurnReceipt struct {
	turnID, leaseID string
	leaseUntil, seq int64
}

// ReadLocalChatReady returns currently claimable turns under the exact execution grant.
func (s *Store) ReadLocalChatReady(ctx context.Context, actor localchat.Principal) ([]localchat.ReadyTurn, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin local chat ready read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	grant, err := localChatExecutor(ctx, tx, actor)
	if err != nil {
		return nil, err
	}
	const query = `SELECT id, kind FROM local_chat_ready_turns
		WHERE chat_id = ? AND agent_id = ? AND revision = (SELECT revision FROM local_chats WHERE id = local_chat_ready_turns.chat_id)
		AND state IN ('ready', 'leased') AND lease_until_ms <= ?
		AND ((kind = 'request' AND request_seq > ?) OR (kind = 'plan' AND plan_grant_digest = ?))
		ORDER BY created_at_ms, id LIMIT ?`
	return queryAll(ctx, tx, query, func(rows *sql.Rows) (localchat.ReadyTurn, error) {
		var turn localchat.ReadyTurn
		err := rows.Scan(&turn.ID, &turn.Kind)
		return turn, err
	}, actor.ChatID, actor.AgentID, s.clock.Now().UnixMilli(), grant.HistoryAfter, actor.Digest[:], localchat.MaxPage)
}

// ClaimLocalChatTurn starts exactly one lease and stores the original receipt.
func (s *Store) ClaimLocalChatTurn(ctx context.Context, actor localchat.Principal, requestID, turnID string) (localchat.Claim, error) {
	var out localchat.Claim
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return out, fmt.Errorf("begin local chat claim: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	grant, err := localChatExecutor(ctx, tx, actor)
	if err != nil {
		return out, err
	}
	fingerprint, err := localChatDigest(turnID)
	if err != nil {
		return out, err
	}
	prior, replayed, err := readTurnReceipt(ctx, tx, actor, requestID, "claim", fingerprint)
	if err != nil {
		return out, err
	}
	turn, err := readExactChatTurn(ctx, tx, grant, turnID)
	if err != nil {
		return out, err
	}
	now := s.clock.Now()
	if replayed {
		return turn.localClaim(actor, prior, now.UnixMilli(), true), nil
	}
	if (turn.state != "ready" && turn.state != "leased") || turn.leaseUntil > now.UnixMilli() {
		return out, localchat.ErrTurnUnavailable
	}
	leaseUntil := now.Add(localchat.TurnLease).UnixMilli()
	const lease = `UPDATE local_chat_ready_turns SET state = 'leased', lease_id = ?, lease_digest = ?, lease_until_ms = ? WHERE id = ?`
	if _, err := tx.ExecContext(ctx, lease, requestID, actor.Digest[:], leaseUntil, turnID); err != nil {
		return out, fmt.Errorf("lease local chat turn: %w", err)
	}
	receipt := localChatTurnReceipt{turnID: turnID, leaseID: requestID, leaseUntil: leaseUntil}
	if err := writeTurnReceipt(ctx, tx, actor, requestID, "claim", fingerprint, receipt); err != nil {
		return out, err
	}
	if err := tx.Commit(); err != nil {
		return out, fmt.Errorf("commit local chat claim: %w", err)
	}
	return localchat.Claim{TurnID: turnID, Kind: turn.kind, LeaseID: requestID, LeaseUntilMS: leaseUntil, Active: true, Goal: turn.goal}, nil
}

// CompleteLocalChatTurn completes the agent's live claim and optionally publishes
// one attributed reply to its fixed recipient in the same commit.
func (s *Store) CompleteLocalChatTurn(ctx context.Context, actor localchat.Principal, requestID string, in localchat.Completion) (localchat.CompletedTurn, error) {
	var out localchat.CompletedTurn
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return out, fmt.Errorf("begin local chat completion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	grant, err := localChatExecutor(ctx, tx, actor)
	if err != nil {
		return out, err
	}
	fp, err := localChatDigest(in)
	if err != nil {
		return out, err
	}
	prior, found, err := readTurnReceipt(ctx, tx, actor, requestID, "complete", fp)
	if err != nil {
		return out, err
	}
	if found {
		return localchat.CompletedTurn{TurnID: prior.turnID, MessageSeq: prior.seq, Replayed: true}, nil
	}
	turn, err := readExactChatTurn(ctx, tx, grant, in.TurnID)
	if err != nil {
		return out, err
	}
	now := s.clock.Now().UnixMilli()
	if !turn.leaseHolds(actor, in.LeaseID, now) {
		return out, localchat.ErrTurnUnavailable
	}
	seq, err := writeChatTurnReply(ctx, tx, grant, turn.replyTo, requestID, in.Text, fp, now)
	if err != nil {
		return out, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE local_chat_ready_turns SET state = 'completed' WHERE id = ?`, in.TurnID); err != nil {
		return out, fmt.Errorf("complete local chat turn: %w", err)
	}
	receipt := localChatTurnReceipt{turnID: in.TurnID, leaseID: in.LeaseID, seq: seq}
	if err := writeTurnReceipt(ctx, tx, actor, requestID, "complete", fp, receipt); err != nil {
		return out, err
	}
	if err := tx.Commit(); err != nil {
		return out, fmt.Errorf("commit local chat completion: %w", err)
	}
	return localchat.CompletedTurn{TurnID: in.TurnID, MessageSeq: seq}, nil
}

func localChatExecutor(ctx context.Context, tx *sql.Tx, actor localchat.Principal) (localchat.Grant, error) {
	grant, after, err := readLocalChatGrant(ctx, tx, actor)
	if err != nil {
		return grant, err
	}
	if !grant.ExecuteOwnTurns {
		return localchat.Grant{}, localchat.ErrUnauthorized
	}
	grant.HistoryAfter = after
	return grant, nil
}

func readExactChatTurn(ctx context.Context, tx *sql.Tx, grant localchat.Grant, turnID string) (storedChatTurn, error) {
	const query = `SELECT kind, goal, reply_to_agent, state, lease_id, lease_digest, lease_until_ms
		FROM local_chat_ready_turns WHERE id = ? AND chat_id = ? AND agent_id = ?
		AND revision = (SELECT revision FROM local_chats WHERE id = local_chat_ready_turns.chat_id)
		AND ((kind = 'request' AND request_seq > ?) OR (kind = 'plan' AND plan_grant_digest = ?))`
	var out storedChatTurn
	err := tx.QueryRowContext(ctx, query, turnID, grant.ChatID, grant.AgentID, grant.HistoryAfter, grant.Digest[:]).Scan(&out.kind, &out.goal, &out.replyTo, &out.state, &out.leaseID, &out.leaseDigest, &out.leaseUntil)
	if errors.Is(err, sql.ErrNoRows) {
		return out, localchat.ErrUnauthorized
	}
	if err != nil {
		return out, fmt.Errorf("read exact local chat turn: %w", err)
	}
	return out, nil
}

func (t storedChatTurn) leaseHolds(actor localchat.Principal, leaseID string, nowMS int64) bool {
	return t.state == "leased" && t.leaseID == leaseID && t.leaseUntil > nowMS && subtle.ConstantTimeCompare(t.leaseDigest, actor.Digest[:]) == 1
}

func (t storedChatTurn) localClaim(actor localchat.Principal, receipt localChatTurnReceipt, now int64, replayed bool) localchat.Claim {
	out := localchat.Claim{TurnID: receipt.turnID, Kind: t.kind, LeaseID: receipt.leaseID, LeaseUntilMS: receipt.leaseUntil, Replayed: replayed}
	out.Active = t.leaseHolds(actor, receipt.leaseID, now)
	if out.Active {
		out.Goal = t.goal
	}
	return out
}

func readTurnReceipt(ctx context.Context, tx *sql.Tx, actor localchat.Principal, requestID, action string, fp [32]byte) (localChatTurnReceipt, bool, error) {
	const query = `SELECT action, grant_digest, fingerprint, turn_id, lease_id, lease_until_ms, message_seq FROM local_chat_turn_receipts
		WHERE chat_id = ? AND agent_id = ? AND request_id = ?`
	var out localChatTurnReceipt
	var storedAction string
	var digest, fingerprint []byte
	err := tx.QueryRowContext(ctx, query, actor.ChatID, actor.AgentID, requestID).Scan(&storedAction, &digest, &fingerprint, &out.turnID, &out.leaseID, &out.leaseUntil, &out.seq)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return out, false, nil
	case err != nil:
		return out, false, fmt.Errorf("read local chat turn receipt: %w", err)
	case subtle.ConstantTimeCompare(digest, actor.Digest[:]) != 1:
		return localChatTurnReceipt{}, true, localchat.ErrUnauthorized
	case storedAction != action || !bytes.Equal(fingerprint, fp[:]):
		return localChatTurnReceipt{}, true, localchat.ErrConflict
	default:
		return out, true, nil
	}
}

func writeTurnReceipt(ctx context.Context, tx *sql.Tx, actor localchat.Principal, requestID, action string, fp [32]byte, receipt localChatTurnReceipt) error {
	const insert = `INSERT INTO local_chat_turn_receipts (chat_id, agent_id, request_id, action, grant_digest, fingerprint, turn_id, lease_id, lease_until_ms, message_seq)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	if _, err := tx.ExecContext(ctx, insert, actor.ChatID, actor.AgentID, requestID, action, actor.Digest[:], fp[:], receipt.turnID, receipt.leaseID, receipt.leaseUntil, receipt.seq); err != nil {
		return fmt.Errorf("write local chat turn receipt: %w", err)
	}
	return nil
}

func writeChatTurnReply(ctx context.Context, tx *sql.Tx, grant localchat.Grant, to, requestID, text string, fp [32]byte, now int64) (int64, error) {
	if text == "" {
		return 0, nil
	}
	post := localchat.Post{RecipientID: to, Text: text}
	recipients, err := localChatRecipients(grant, post)
	if err != nil {
		return 0, err
	}
	seq, err := reserveLocalChatSeq(ctx, tx, grant.ChatID)
	if err != nil {
		return 0, err
	}
	key, err := localChatDigest(requestID)
	if err != nil {
		return 0, err
	}
	ref := localchat.TurnResultCommandPrefix + hex.EncodeToString(key[:16])
	return seq, insertLocalChatPost(ctx, tx, grant.Principal, ref, fp, localchat.Receipt{Seq: seq}, post, recipients, now)
}
