package worksqlite

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/domain/agentplan"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/localchat"
)

type dueChatPlan struct {
	actor localchat.Principal
	id    string
}

// DispatchLocalChatPlans materializes a bounded batch of due Chat plans.
func (s *Store) DispatchLocalChatPlans(ctx context.Context) error {
	const query = `SELECT chat_id, agent_id, grant_digest, id FROM local_chat_plans
		WHERE status = 'active' AND next_at_ms > 0 AND next_at_ms <= ? ORDER BY next_at_ms, chat_id, agent_id, id LIMIT ?`
	plans, err := queryAll(ctx, s.db, query, func(r *sql.Rows) (dueChatPlan, error) {
		var p dueChatPlan
		var digest []byte
		if err := r.Scan(&p.actor.ChatID, &p.actor.AgentID, &digest, &p.id); err != nil {
			return p, err
		}
		if len(digest) != len(p.actor.Digest) {
			return p, fmt.Errorf("invalid persisted local chat plan grant")
		}
		p.actor.Digest = [32]byte(digest)
		return p, nil
	}, s.clock.Now().UnixMilli(), localchat.MaxPage)
	if err != nil {
		return err
	}
	for _, p := range plans {
		if err := s.dispatchLocalChatPlan(ctx, p); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) dispatchLocalChatPlan(ctx context.Context, due dueChatPlan) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return fmt.Errorf("begin local chat plan dispatch: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	grant, err := chatPlannerGrant(ctx, tx, due.actor)
	if errors.Is(err, localchat.ErrUnauthorized) {
		// The grant or roster changed after enumeration. Its revocation transaction retired the plans and turns.
		return nil
	}
	if err != nil {
		return err
	}
	plan, err := readExactChatPlan(ctx, tx, grant, due.id)
	if errors.Is(err, localchat.ErrUnauthorized) {
		return nil
	}
	if err != nil {
		return err
	}
	now := s.clock.Now().UnixMilli()
	if plan.Status != "active" || plan.NextAtMS <= 0 || plan.NextAtMS > now {
		return nil
	}
	if plan.ReplyTo != "" && !slices.Contains(grant.Recipients, plan.ReplyTo) {
		if err := cancelChatPlanTurn(ctx, tx, plan.LastTurnID); err != nil {
			return err
		}
		plan.Status, plan.NextAtMS, plan.Version = "revoked", 0, plan.Version+1
	} else if err := materializeChatPlan(ctx, tx, grant, &plan, now); err != nil {
		return err
	}
	if err := saveChatPlan(ctx, tx, grant.ChatID, grant.AgentID, plan); err != nil {
		return err
	}
	return tx.Commit()
}

func materializeChatPlan(ctx context.Context, tx *sql.Tx, grant localchat.Grant, plan *localchat.Plan, now int64) error {
	if plan.LastTurnID != "" {
		var open bool
		const last = `SELECT EXISTS (SELECT 1 FROM local_chat_ready_turns WHERE id = ? AND state IN ('ready', 'leased'))`
		if err := tx.QueryRowContext(ctx, last, plan.LastTurnID).Scan(&open); err != nil {
			return fmt.Errorf("check open planned chat turn: %w", err)
		}
		if open {
			plan.NextAtMS = now + (30 * time.Second).Milliseconds()
			return nil
		}
	}
	idHash, err := localChatDigest(struct {
		Chat, Agent, Plan string
		Run               int64
	}{Chat: grant.ChatID, Agent: grant.AgentID, Plan: plan.ID, Run: plan.RunCount + 1})
	if err != nil {
		return err
	}
	id := "local-chat-plan-turn-" + hex.EncodeToString(idHash[:16])
	const insert = `INSERT INTO local_chat_ready_turns (id, chat_id, agent_id, revision, kind, goal, reply_to_agent, created_at_ms, plan_grant_digest)
		VALUES (?, ?, ?, ?, 'plan', ?, ?, ?, ?)`
	if _, err := tx.ExecContext(ctx, insert, id, grant.ChatID, grant.AgentID, grant.Revision, plan.Text, plan.ReplyTo, now, grant.Digest[:]); err != nil {
		return fmt.Errorf("materialize local chat plan turn: %w", err)
	}
	plan.RunCount++
	plan.Version++
	plan.LastTurnID = id
	switch plan.Kind {
	case agentplan.Once:
		plan.Status, plan.NextAtMS = "done", 0
	case agentplan.Repeat:
		plan.NextAtMS = agentplan.AfterTurn(now, plan.IntervalMinutes)
	case agentplan.Event:
		plan.NextAtMS = 0
	default:
		return fmt.Errorf("invalid kind of persisted local chat plan")
	}
	return nil
}

// SignalLocalChatPlan records one owner event and arms exactly its matching plans.
func (s *Store) SignalLocalChatPlan(ctx context.Context, chatID, ownerID, key, eventID string) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return fmt.Errorf("begin local chat plan signal: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var owns bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM local_chats WHERE id = ? AND owner_id = ?)`, chatID, ownerID).Scan(&owns); err != nil {
		return fmt.Errorf("check local chat signal owner: %w", err)
	}
	if !owns {
		return localchat.ErrUnauthorized
	}
	const insert = `INSERT INTO local_chat_plan_events (chat_id, event_id, event_key) VALUES (?, ?, ?)
		ON CONFLICT (chat_id, event_id) DO NOTHING`
	result, err := tx.ExecContext(ctx, insert, chatID, eventID, key)
	if err != nil {
		return fmt.Errorf("record local chat plan event: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		var previous string
		const replay = `SELECT event_key FROM local_chat_plan_events WHERE chat_id = ? AND event_id = ?`
		if err := tx.QueryRowContext(ctx, replay, chatID, eventID).Scan(&previous); err != nil {
			return fmt.Errorf("read local chat event receipt: %w", err)
		}
		if previous != key {
			return localchat.ErrConflict
		}
		return nil
	}
	const arm = `UPDATE local_chat_plans SET next_at_ms = ?
		WHERE chat_id = ? AND owner_id = ? AND kind = 'event' AND status = 'active' AND event_key = ? AND next_at_ms = 0`
	if _, err := tx.ExecContext(ctx, arm, s.clock.Now().UnixMilli(), chatID, ownerID, key); err != nil {
		return fmt.Errorf("arm local chat plan event: %w", err)
	}
	return tx.Commit()
}
