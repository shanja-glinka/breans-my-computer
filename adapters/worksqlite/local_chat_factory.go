package worksqlite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/localchat"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// CreateLocalChat admits a bounded native roster and saves creation and receipt atomically.
func (s *Store) CreateLocalChat(ctx context.Context, scope localchat.FactoryScope, commandID string, draft localchat.Draft) (localchat.Creation, error) {
	var out localchat.Creation
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return out, fmt.Errorf("begin local chat creation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	grant, err := readAgentPostGrant(ctx, tx, scope.WorkID, scope.ParticipantID, scope.Digest)
	if errors.Is(err, workstate.ErrAgentPostUnauthorized) || err == nil && grant.CreateChats == 0 {
		return out, localchat.ErrUnauthorized
	}
	if err != nil {
		return out, err
	}
	fingerprint, err := localChatDigest(draft)
	if err != nil {
		return out, err
	}
	key := [5]string{scope.WorkID, grant.OwnerID, grant.ParticipantID, grant.AgentID, commandID}
	if prior, found, err := readLocalChatCreation(ctx, tx, key, fingerprint); found || err != nil {
		return prior, err
	}
	now := s.clock.Now()
	if err := admitLocalChat(ctx, tx, scope.WorkID, grant, now.Add(-localchat.InstallCreationWindow).UnixMilli()); err != nil {
		return out, err
	}
	members := make([]work.Participant, 0, len(draft.AgentIDs))
	for _, id := range draft.AgentIDs {
		members = append(members, work.Participant{AgentID: id})
	}
	if err := verifyLocalTeam(ctx, tx, scope.WorkID, grant, members); err != nil {
		if errors.Is(err, workstate.ErrAgentPostUnauthorized) {
			return out, localchat.ErrUnauthorized
		}
		return out, err
	}
	idHash, err := localChatDigest(key)
	if err != nil {
		return out, err
	}
	id := "local-chat-" + hex.EncodeToString(idHash[:16])
	if err := insertLocalChat(ctx, tx, id, grant, draft, now.UnixMilli()); err != nil {
		return out, err
	}
	const write = `INSERT INTO local_chat_creations
		(source_work_id, owner_id, creator_participant_id, creator_agent_id, command_id, fingerprint, chat_id)
		VALUES (?, ?, ?, ?, ?, ?, ?)`
	if _, err := tx.ExecContext(ctx, write, key[0], key[1], key[2], key[3], key[4], fingerprint[:], id); err != nil {
		return out, fmt.Errorf("save local chat receipt: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return out, fmt.Errorf("commit local chat creation: %w", err)
	}
	return localchat.Creation{ChatID: id, Kind: draft.Kind}, nil
}

func readLocalChatCreation(ctx context.Context, tx *sql.Tx, key [5]string, fp [32]byte) (localchat.Creation, bool, error) {
	const query = `SELECT c.chat_id, h.kind, c.fingerprint
		FROM local_chat_creations c JOIN local_chats h ON h.id = c.chat_id
		WHERE c.source_work_id = ? AND c.owner_id = ? AND c.creator_participant_id = ? AND c.creator_agent_id = ? AND c.command_id = ?`
	var out localchat.Creation
	var stored []byte
	err := tx.QueryRowContext(ctx, query, key[0], key[1], key[2], key[3], key[4]).Scan(&out.ChatID, &out.Kind, &stored)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return out, false, nil
	case err != nil:
		return out, false, fmt.Errorf("read local chat receipt: %w", err)
	case !bytes.Equal(stored, fp[:]):
		return localchat.Creation{}, true, localchat.ErrConflict
	default:
		out.Replayed = true
		return out, true, nil
	}
}

func admitLocalChat(ctx context.Context, tx *sql.Tx, sourceID string, grant workstate.AgentPostGrant, afterMS int64) error {
	const query = `SELECT stopped_seq,
		(SELECT COUNT(*) FROM local_chat_creations WHERE source_work_id = ? AND owner_id = ? AND creator_participant_id = ?),
		(SELECT COUNT(*) FROM local_chats WHERE created_at_ms > ?)
		FROM works WHERE id = ?`
	var stopped int64
	var created, installed int
	if err := tx.QueryRowContext(ctx, query, sourceID, grant.OwnerID, grant.ParticipantID, afterMS, sourceID).Scan(&stopped, &created, &installed); err != nil {
		return fmt.Errorf("read local chat creation admission: %w", err)
	}
	if stopped > 0 {
		return localchat.ErrUnauthorized
	}
	if created >= grant.CreateChats || installed >= localchat.InstallCreationLimit {
		return localchat.ErrCreationLimit
	}
	return nil
}

func insertLocalChat(ctx context.Context, tx *sql.Tx, id string, grant workstate.AgentPostGrant, draft localchat.Draft, nowMS int64) error {
	const create = `INSERT INTO local_chats (id, owner_id, kind, revision, next_seq, created_at_ms) VALUES (?, ?, ?, 1, 1, ?)`
	if _, err := tx.ExecContext(ctx, create, id, grant.OwnerID, draft.Kind, nowMS); err != nil {
		return fmt.Errorf("create local chat: %w", err)
	}
	for _, agentID := range draft.AgentIDs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO local_chat_members (chat_id, agent_id) VALUES (?, ?)`, id, agentID); err != nil {
			return fmt.Errorf("create local chat member: %w", err)
		}
	}
	return nil
}

func localChatDigest(value any) ([32]byte, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return [32]byte{}, fmt.Errorf("encode local chat fingerprint: %w", err)
	}
	return sha256.Sum256(encoded), nil
}
