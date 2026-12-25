package worksqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/domain/agentplan"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/localchat"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

const chatPlanColumns = `id, kind, event_key, text, reply_to_agent, first_at_ms, next_at_ms, interval_minutes, status, version, run_count, last_turn_id`

func scanChatPlan(row interface{ Scan(...any) error }) (localchat.Plan, error) {
	var p localchat.Plan
	err := row.Scan(&p.ID, &p.Kind, &p.EventKey, &p.Text, &p.ReplyTo, &p.FirstAtMS, &p.NextAtMS, &p.IntervalMinutes, &p.Status, &p.Version, &p.RunCount, &p.LastTurnID)
	return p, err
}

func chatPlannerGrant(ctx context.Context, tx *sql.Tx, actor localchat.Principal) (localchat.Grant, error) {
	grant, err := localChatExecutor(ctx, tx, actor)
	if err != nil {
		return grant, err
	}
	if !grant.ScheduleOwn {
		return localchat.Grant{}, localchat.ErrUnauthorized
	}
	return grant, nil
}

// ReadLocalChatPlans reads active schedules or one exact plan of the live grant.
func (s *Store) ReadLocalChatPlans(ctx context.Context, actor localchat.Principal, id string) (localchat.PlanAnswer, error) {
	var out localchat.PlanAnswer
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, fmt.Errorf("begin local chat plan read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	grant, err := chatPlannerGrant(ctx, tx, actor)
	if err != nil {
		return out, err
	}
	if id != "" {
		p, err := readExactChatPlan(ctx, tx, grant, id)
		if err != nil {
			return out, err
		}
		return localchat.PlanAnswer{Plans: []localchat.Plan{p}}, nil
	}
	const query = `SELECT ` + chatPlanColumns + ` FROM local_chat_plans
		WHERE chat_id = ? AND agent_id = ? AND revision = ? AND grant_digest = ? AND status IN ('active', 'paused') ORDER BY id`
	out.Plans, err = queryAll(ctx, tx, query, func(r *sql.Rows) (localchat.Plan, error) { return scanChatPlan(r) }, actor.ChatID, actor.AgentID, grant.Revision, actor.Digest[:])
	return out, err
}

// ChangeLocalChatPlan writes a versioned plan and its stable receipt together.
func (s *Store) ChangeLocalChatPlan(ctx context.Context, actor localchat.Principal, cmd string, change localchat.PlanChange) (localchat.PlanAnswer, error) {
	var out localchat.PlanAnswer
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return out, fmt.Errorf("begin local chat plan change: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	grant, err := chatPlannerGrant(ctx, tx, actor)
	if err != nil {
		return out, err
	}
	fp, err := localChatDigest(change)
	if err != nil {
		return out, err
	}
	if old, found, err := readChatPlanReceipt(ctx, tx, actor, cmd, fp); found || err != nil {
		return old, err
	}
	if change.Plan.ReplyTo != "" && !slices.Contains(grant.Recipients, change.Plan.ReplyTo) {
		return out, localchat.ErrUnauthorized
	}
	p, err := applyLocalChatPlan(ctx, tx, grant, change, s.clock.Now().UnixMilli())
	if err != nil {
		return out, err
	}
	encoded, err := json.Marshal(p)
	if err != nil {
		return out, fmt.Errorf("encode local chat plan receipt: %w", err)
	}
	const receipt = `INSERT INTO local_chat_plan_receipts (chat_id, agent_id, command_id, grant_digest, fingerprint, result)
		VALUES (?, ?, ?, ?, ?, ?)`
	if _, err := tx.ExecContext(ctx, receipt, actor.ChatID, actor.AgentID, cmd, actor.Digest[:], fp[:], string(encoded)); err != nil {
		return out, fmt.Errorf("write local chat plan receipt: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return out, fmt.Errorf("commit local chat plan: %w", err)
	}
	return localchat.PlanAnswer{Plans: []localchat.Plan{p}}, nil
}

func readChatPlanReceipt(ctx context.Context, tx *sql.Tx, actor localchat.Principal, cmd string, fp [32]byte) (localchat.PlanAnswer, bool, error) {
	const query = `SELECT grant_digest, fingerprint, result FROM local_chat_plan_receipts WHERE chat_id = ? AND agent_id = ? AND command_id = ?`
	var digest, fingerprint []byte
	var raw string
	err := tx.QueryRowContext(ctx, query, actor.ChatID, actor.AgentID, cmd).Scan(&digest, &fingerprint, &raw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return localchat.PlanAnswer{}, false, nil
	case err != nil:
		return localchat.PlanAnswer{}, false, fmt.Errorf("read local chat plan receipt: %w", err)
	case !bytes.Equal(digest, actor.Digest[:]):
		return localchat.PlanAnswer{}, true, localchat.ErrUnauthorized
	case !bytes.Equal(fingerprint, fp[:]):
		return localchat.PlanAnswer{}, true, localchat.ErrConflict
	}
	var p localchat.Plan
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return localchat.PlanAnswer{}, true, fmt.Errorf("decode local chat plan receipt: %w", err)
	}
	return localchat.PlanAnswer{Plans: []localchat.Plan{p}, Replayed: true}, true, nil
}

func readExactChatPlan(ctx context.Context, tx *sql.Tx, grant localchat.Grant, id string) (localchat.Plan, error) {
	const query = `SELECT ` + chatPlanColumns + ` FROM local_chat_plans
		WHERE chat_id = ? AND agent_id = ? AND id = ? AND revision = ? AND grant_digest = ?`
	p, err := scanChatPlan(tx.QueryRowContext(ctx, query, grant.ChatID, grant.AgentID, id, grant.Revision, grant.Digest[:]))
	if errors.Is(err, sql.ErrNoRows) {
		return p, localchat.ErrUnauthorized
	}
	if err != nil {
		return p, fmt.Errorf("read exact local chat plan: %w", err)
	}
	return p, nil
}

func applyLocalChatPlan(ctx context.Context, tx *sql.Tx, grant localchat.Grant, change localchat.PlanChange, now int64) (localchat.Plan, error) {
	in := change.Plan
	if (change.Action == "create" || change.Action == "update") && in.Kind != agentplan.Event && in.FirstAtMS <= now {
		return in, localchat.ErrInvalid
	}
	if change.Action == "create" {
		return createLocalChatPlan(ctx, tx, grant, in, now)
	}
	p, err := readExactChatPlan(ctx, tx, grant, in.ID)
	if err != nil {
		return p, err
	}
	if p.Version != in.Version {
		return p, localchat.ErrPlanRevision
	}
	mutable := p.Status == "active" || p.Status == "paused"
	switch {
	case change.Action == "update" && mutable:
		p.Kind, p.EventKey, p.Text, p.ReplyTo = in.Kind, in.EventKey, in.Text, in.ReplyTo
		p.FirstAtMS, p.NextAtMS, p.IntervalMinutes = in.FirstAtMS, in.NextAtMS, in.IntervalMinutes
	case change.Action == "pause" && p.Status == "active":
		p.Status = "paused"
		if p.Kind == agentplan.Event {
			p.NextAtMS = 0
		}
	case change.Action == "resume" && p.Status == "paused":
		p.Status = "active"
		if p.Kind != agentplan.Event {
			p.NextAtMS = max(p.NextAtMS, now)
		}
	case change.Action == "stop" && (mutable || p.Status == "done"):
		p.Status, p.NextAtMS = "stopped", 0
		if err := cancelChatPlanTurn(ctx, tx, p.LastTurnID); err != nil {
			return p, err
		}
	default:
		return p, localchat.ErrPlanRevision
	}
	p.Version++
	if err := saveChatPlan(ctx, tx, grant.ChatID, grant.AgentID, p); err != nil {
		return p, err
	}
	return p, nil
}

func createLocalChatPlan(ctx context.Context, tx *sql.Tx, grant localchat.Grant, p localchat.Plan, now int64) (localchat.Plan, error) {
	if err := checkLocalScheduleBudget(ctx, tx, grant.OwnerID, now); err != nil {
		if errors.Is(err, workstate.ErrTimerLimit) {
			return p, localchat.ErrPlanLimit
		}
		return p, err
	}
	p.Status, p.Version = "active", 1
	const insert = `INSERT INTO local_chat_plans
		(chat_id, agent_id, id, owner_id, revision, grant_digest, kind, event_key, text, reply_to_agent, first_at_ms, next_at_ms,
		 interval_minutes, status, version) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (chat_id, agent_id, id) DO NOTHING`
	result, err := tx.ExecContext(ctx, insert, grant.ChatID, grant.AgentID, p.ID, grant.OwnerID, grant.Revision, grant.Digest[:],
		p.Kind, p.EventKey, p.Text, p.ReplyTo, p.FirstAtMS, p.NextAtMS, p.IntervalMinutes, p.Status, p.Version)
	if err != nil {
		return p, fmt.Errorf("insert local chat plan: %w", err)
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return p, localchat.ErrPlanRevision
	}
	return p, err
}

func saveChatPlan(ctx context.Context, tx *sql.Tx, chatID, agentID string, p localchat.Plan) error {
	const update = `UPDATE local_chat_plans SET kind = ?, event_key = ?, text = ?, reply_to_agent = ?, first_at_ms = ?, next_at_ms = ?,
		interval_minutes = ?, status = ?, version = ?, run_count = ?, last_turn_id = ?
		WHERE chat_id = ? AND agent_id = ? AND id = ?`
	if _, err := tx.ExecContext(ctx, update, p.Kind, p.EventKey, p.Text, p.ReplyTo, p.FirstAtMS, p.NextAtMS, p.IntervalMinutes,
		p.Status, p.Version, p.RunCount, p.LastTurnID, chatID, agentID, p.ID); err != nil {
		return fmt.Errorf("update local chat plan: %w", err)
	}
	return nil
}

func cancelChatPlanTurn(ctx context.Context, tx *sql.Tx, id string) error {
	if id == "" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE local_chat_ready_turns SET state = 'canceled' WHERE id = ? AND kind = 'plan' AND state IN ('ready', 'leased')`, id); err != nil {
		return fmt.Errorf("cancel a planned chat turn: %w", err)
	}
	return nil
}
