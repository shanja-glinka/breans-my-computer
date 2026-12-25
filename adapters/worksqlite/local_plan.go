package worksqlite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const planColumns = `id, kind, event_key, text, first_at_ms, next_at_ms, interval_minutes, status, version, run_count, last_item_id`

func scanLocalPlan(row interface{ Scan(...any) error }) (workstate.LocalPlan, error) {
	var p workstate.LocalPlan
	err := row.Scan(&p.ID, &p.Kind, &p.EventKey, &p.Text, &p.FirstAtMs, &p.NextAtMs, &p.IntervalMinutes, &p.Status, &p.Version, &p.RunCount, &p.LastItemID)
	return p, err
}

func beginPlanTx(ctx context.Context, db *sql.DB) (*sql.Tx, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return nil, fmt.Errorf("begin local plan transaction: %w", err)
	}
	return tx, nil
}

func checkPlanGrant(ctx context.Context, tx *sql.Tx, actor workstate.LocalPlanActor) (workstate.AgentPostGrant, error) {
	grant, err := readAgentPostGrant(ctx, tx, actor.WorkID, actor.ParticipantID, actor.Digest)
	if err != nil {
		return grant, err
	}
	var local bool
	var stopped int64
	if err := tx.QueryRowContext(ctx, `SELECT local_only, stopped_seq FROM works WHERE id = ?`, actor.WorkID).Scan(&local, &stopped); err != nil {
		return grant, fmt.Errorf("read local plan Work: %w", err)
	}
	if !local || stopped > 0 || !grant.ScheduleOwn {
		return grant, workstate.ErrAgentPostUnauthorized
	}
	return grant, nil
}

// ReadLocalPlans lists live plans or inspects an exact plan created under the current grant.
func (s *Store) ReadLocalPlans(ctx context.Context, actor workstate.LocalPlanActor, planID string) ([]workstate.LocalPlan, error) {
	tx, err := beginPlanTx(ctx, s.db)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := checkPlanGrant(ctx, tx, actor); err != nil {
		return nil, err
	}
	const base = `SELECT ` + planColumns + ` FROM local_agent_plans WHERE work_id = ? AND participant_id = ? AND grant_digest = ?`
	if planID != "" {
		p, err := scanLocalPlan(tx.QueryRowContext(ctx, base+` AND id = ?`, actor.WorkID, actor.ParticipantID, actor.Digest[:], planID))
		if errors.Is(err, sql.ErrNoRows) {
			return nil, workstate.ErrTimerNotFound
		}
		if err != nil {
			return nil, fmt.Errorf("read local plan: %w", err)
		}
		return []workstate.LocalPlan{p}, nil
	}
	return queryAll(ctx, tx, base+` AND status IN ('active', 'paused') ORDER BY id`,
		func(row *sql.Rows) (workstate.LocalPlan, error) { return scanLocalPlan(row) }, actor.WorkID, actor.ParticipantID, actor.Digest[:])
}

// ChangeLocalPlan checks grant, replay, revision and limits under the same lock as the write.
func (s *Store) ChangeLocalPlan(ctx context.Context, actor workstate.LocalPlanActor, req workstate.LocalPlanChange) (workstate.LocalPlanAnswer, error) {
	var out workstate.LocalPlanAnswer
	encoded, err := json.Marshal(req)
	if err != nil {
		return out, err
	}
	fp := sha256.Sum256(encoded)
	tx, err := beginPlanTx(ctx, s.db)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback() }()
	grant, err := checkPlanGrant(ctx, tx, actor)
	if err != nil {
		return out, err
	}
	const receiptKey = `work_id = ? AND participant_id = ? AND grant_digest = ? AND command_id = ?`
	args := []any{actor.WorkID, actor.ParticipantID, actor.Digest[:], req.CommandID}
	var previous []byte
	var raw string
	err = tx.QueryRowContext(ctx, `SELECT fingerprint, result FROM local_agent_plan_receipts WHERE `+receiptKey, args...).Scan(&previous, &raw)
	switch {
	case err == nil:
		if !bytes.Equal(previous, fp[:]) {
			return out, workstate.ErrFingerprintMismatch
		}
		var plan workstate.LocalPlan
		if err := json.Unmarshal([]byte(raw), &plan); err != nil {
			return out, fmt.Errorf("decode local plan receipt: %w", err)
		}
		return workstate.LocalPlanAnswer{Plans: []workstate.LocalPlan{plan}, CommandID: req.CommandID, Replayed: true}, nil
	case !errors.Is(err, sql.ErrNoRows):
		return out, fmt.Errorf("read local plan receipt: %w", err)
	}
	plan, err := s.applyLocalPlanChange(ctx, tx, actor, grant.OwnerID, req)
	if err != nil {
		return out, err
	}
	result, err := json.Marshal(plan)
	if err != nil {
		return out, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO local_agent_plan_receipts
		(work_id, participant_id, grant_digest, command_id, fingerprint, result) VALUES (?, ?, ?, ?, ?, ?)`,
		append(args, fp[:], string(result))...); err != nil {
		return out, fmt.Errorf("save local plan receipt: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return out, fmt.Errorf("commit local plan change: %w", err)
	}
	return workstate.LocalPlanAnswer{Plans: []workstate.LocalPlan{plan}, CommandID: req.CommandID}, nil
}

func (s *Store) applyLocalPlanChange(ctx context.Context, tx *sql.Tx, actor workstate.LocalPlanActor, ownerID string, req workstate.LocalPlanChange) (workstate.LocalPlan, error) {
	args := []any{actor.WorkID, actor.ParticipantID, req.Plan.ID}
	const key = `work_id = ? AND participant_id = ? AND id = ?`
	now := s.clock.Now().UnixMilli()
	if req.Action == "create" {
		return createLocalPlan(ctx, tx, actor, ownerID, req.Plan, now)
	}
	plan, err := scanLocalPlan(tx.QueryRowContext(ctx, `SELECT `+planColumns+` FROM local_agent_plans WHERE `+key+` AND grant_digest = ?`, append(args, actor.Digest[:])...))
	if errors.Is(err, sql.ErrNoRows) {
		return plan, workstate.ErrTimerNotFound
	}
	if err != nil {
		return plan, fmt.Errorf("load previous local plan: %w", err)
	}
	if plan.Version != req.Plan.Version {
		return plan, work.ErrStaleRevision
	}
	switch {
	case req.Action == "update" && (plan.Status == workstate.PlanActive || plan.Status == workstate.PlanPaused):
		if req.Plan.Kind != workstate.PlanEvent && req.Plan.FirstAtMs <= now {
			return plan, workstate.ErrTimerNotFuture
		}
		plan.Kind, plan.EventKey, plan.Text = req.Plan.Kind, req.Plan.EventKey, req.Plan.Text
		plan.FirstAtMs, plan.NextAtMs, plan.IntervalMinutes = req.Plan.FirstAtMs, req.Plan.NextAtMs, req.Plan.IntervalMinutes
	case req.Action == "pause" && plan.Status == workstate.PlanActive:
		plan.Status = workstate.PlanPaused
		if plan.Kind == workstate.PlanEvent {
			plan.NextAtMs = 0
		}
	case req.Action == "resume" && plan.Status == workstate.PlanPaused:
		plan.Status = workstate.PlanActive
		if plan.Kind != workstate.PlanEvent {
			plan.NextAtMs = max(plan.NextAtMs, now)
		}
	case req.Action == "stop" && (plan.Status == workstate.PlanActive || plan.Status == workstate.PlanPaused):
		plan.Status, plan.NextAtMs = workstate.PlanStopped, 0
	default:
		return plan, work.ErrConflict
	}
	plan.Version++
	_, err = tx.ExecContext(ctx, `UPDATE local_agent_plans SET status = ?, kind = ?, event_key = ?, text = ?, first_at_ms = ?, next_at_ms = ?,
		interval_minutes = ?, version = ? WHERE `+key, plan.Status, plan.Kind, plan.EventKey, plan.Text, plan.FirstAtMs,
		plan.NextAtMs, plan.IntervalMinutes, plan.Version, actor.WorkID, actor.ParticipantID, plan.ID)
	return plan, err
}

func createLocalPlan(ctx context.Context, tx *sql.Tx, actor workstate.LocalPlanActor, ownerID string, p workstate.LocalPlan, now int64) (workstate.LocalPlan, error) {
	if p.Kind != workstate.PlanEvent && p.FirstAtMs <= now {
		return p, workstate.ErrTimerNotFuture
	}
	if err := checkLocalScheduleBudget(ctx, tx, ownerID, now); err != nil {
		return p, err
	}
	p.Status, p.Version = workstate.PlanActive, 1
	res, err := tx.ExecContext(ctx, `INSERT INTO local_agent_plans (work_id, participant_id, id, owner_id, grant_digest, kind, event_key,
		text, first_at_ms, next_at_ms, interval_minutes, status, version) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (work_id, participant_id, id) DO NOTHING`, actor.WorkID, actor.ParticipantID, p.ID, ownerID, actor.Digest[:],
		p.Kind, p.EventKey, p.Text, p.FirstAtMs, p.NextAtMs, p.IntervalMinutes, p.Status, p.Version)
	if err != nil {
		return p, fmt.Errorf("insert local plan: %w", err)
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return p, work.ErrConflict
	}
	return p, err
}

func checkLocalScheduleBudget(ctx context.Context, tx *sql.Tx, ownerID string, nowMS int64) error {
	const query = `WITH active(owner_id) AS (
		SELECT owner_id FROM duty_timers WHERE status IN ('pending', 'dispatching')
		UNION ALL SELECT owner_id FROM local_agent_plans WHERE status IN ('active', 'paused')
		UNION ALL SELECT p.owner_id FROM local_agent_plans p JOIN items i ON i.work_id = p.work_id AND i.id = p.last_item_id
		 WHERE p.last_item_id <> '' AND p.status IN ('done', 'stopped', 'revoked')
		 AND i.state NOT IN ('submitted', 'done', 'stopped', 'failed')
		UNION ALL SELECT owner_id FROM local_chat_plans WHERE status IN ('active', 'paused')
		UNION ALL SELECT p.owner_id FROM local_chat_plans p JOIN local_chat_ready_turns t ON t.id = p.last_turn_id
		 WHERE p.status = 'done' AND t.state IN ('ready', 'leased')
		UNION ALL SELECT d.owner_id FROM local_discussion_plans p JOIN local_discussions d ON d.id=p.room
		 WHERE (p.state IN ('waiting_event','planned') AND p.expires_ms>?) OR (p.state='leased' AND p.lease_until_ms>?)
	)
	SELECT count(*) FILTER(WHERE owner_id=?),count(*) FROM active`
	var owned, installed int
	if err := tx.QueryRowContext(ctx, query, nowMS, nowMS, ownerID).Scan(&owned, &installed); err != nil {
		return fmt.Errorf("count active local schedules: %w", err)
	}
	if owned >= workstate.TimerPendingPerOwnerLimit || installed >= 2*workstate.TimerPendingPerOwnerLimit {
		return workstate.ErrTimerLimit
	}
	return nil
}

// EmitLocalPlanEvent arms every eligible plan with this key once under the owner's authority.
func (s *Store) EmitLocalPlanEvent(ctx context.Context, workID, ownerID, key, eventID string) error {
	tx, err := beginPlanTx(ctx, s.db)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var own string
	var local bool
	var stopped int64
	err = tx.QueryRowContext(ctx, `SELECT owner_id, local_only, stopped_seq FROM works WHERE id = ?`, workID).Scan(&own, &local, &stopped)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (!local || stopped > 0 || own != ownerID) {
		return workstate.ErrAgentPostUnauthorized
	}
	if err != nil {
		return fmt.Errorf("verify local plan event owner: %w", err)
	}
	var previous string
	err = tx.QueryRowContext(ctx, `SELECT event_key FROM local_agent_plan_events WHERE work_id = ? AND event_id = ?`, workID, eventID).Scan(&previous)
	if err == nil {
		if previous != key {
			return workstate.ErrFingerprintMismatch
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read local plan event: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO local_agent_plan_events (work_id, event_id, event_key) VALUES (?, ?, ?)`, workID, eventID, key); err != nil {
		return fmt.Errorf("record local plan event: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE local_agent_plans SET next_at_ms = max(?, last_run_ms + ?), version = version + 1
		WHERE work_id = ? AND event_key = ? AND kind = 'event' AND status = 'active' AND next_at_ms = 0`,
		s.clock.Now().UnixMilli(), (15 * time.Minute).Milliseconds(), workID, key); err != nil {
		return fmt.Errorf("arm local plan from event: %w", err)
	}
	return tx.Commit()
}
