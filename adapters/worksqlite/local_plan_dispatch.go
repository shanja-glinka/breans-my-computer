package worksqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/domain/agentplan"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type dueLocalPlan struct {
	workID        string
	participantID string
	id            string
}

// DispatchLocalPlans applies each due plan in a transaction with the corresponding Work journal entry.
func (s *Store) DispatchLocalPlans(ctx context.Context, prepare func(workID, participantID string, plan workstate.LocalPlan) (workstate.LocalPlanExecution, error)) error {
	const query = `SELECT work_id, participant_id, id FROM local_agent_plans
		WHERE status = 'active' AND next_at_ms > 0 AND next_at_ms <= ?
		ORDER BY next_at_ms, work_id, participant_id, id LIMIT ?`
	plans, err := queryAll(ctx, s.db, query, func(row *sql.Rows) (dueLocalPlan, error) {
		var p dueLocalPlan
		err := row.Scan(&p.workID, &p.participantID, &p.id)
		return p, err
	}, s.clock.Now().UnixMilli(), workstate.TimerEvaluationBatchLimit)
	if err != nil {
		return fmt.Errorf("list due local plans: %w", err)
	}
	var failures error
	for _, plan := range plans {
		failures = errors.Join(failures, s.dispatchLocalPlan(ctx, plan, prepare))
	}
	return failures
}

func (s *Store) dispatchLocalPlan(ctx context.Context, due dueLocalPlan, prepare func(string, string, workstate.LocalPlan) (workstate.LocalPlanExecution, error)) error {
	tx, err := beginPlanTx(ctx, s.db)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	const key = `work_id = ? AND participant_id = ? AND id = ?`
	now := s.clock.Now().UnixMilli()
	args := []any{due.workID, due.participantID, due.id}
	plan, err := scanLocalPlan(tx.QueryRowContext(ctx, `SELECT `+planColumns+` FROM local_agent_plans WHERE `+key, args...))
	if err != nil {
		return fmt.Errorf("read due local plan: %w", err)
	}
	if plan.Status != workstate.PlanActive || plan.NextAtMs <= 0 || plan.NextAtMs > now {
		return nil
	}
	change, err := s.applyDueLocalPlan(ctx, tx, due, &plan, now, prepare)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE local_agent_plans SET status = ?, next_at_ms = ?, version = version + 1,
		last_run_ms = CASE WHEN run_count < ? THEN ? ELSE last_run_ms END, run_count = ?, last_item_id = ? WHERE `+key,
		plan.Status, plan.NextAtMs, plan.RunCount, now, plan.RunCount, plan.LastItemID, due.workID, due.participantID, due.id); err != nil {
		return fmt.Errorf("settle due local plan: %w", err)
	}
	return s.commitWork(tx, change)
}

func (s *Store) applyDueLocalPlan(ctx context.Context, tx *sql.Tx, due dueLocalPlan, plan *workstate.LocalPlan, now int64, prepare func(string, string, workstate.LocalPlan) (workstate.LocalPlanExecution, error)) (workChange, error) {
	const grantQuery = `SELECT g.digest FROM local_agent_plans AS lp
		JOIN agent_post_grants AS g ON g.work_id = lp.work_id AND g.participant_id = lp.participant_id
			AND g.owner_id = lp.owner_id AND g.schedule_own = 1 AND g.digest = lp.grant_digest
		JOIN works AS w ON w.id = lp.work_id AND w.owner_id = lp.owner_id AND w.config_revision = g.config_revision AND w.local_only = 1 AND w.stopped_seq = 0
		JOIN participants AS p ON p.work_id = w.id AND p.id = lp.participant_id AND p.agent_id = g.agent_id
		WHERE lp.work_id = ? AND lp.participant_id = ? AND lp.id = ?`
	var digest []byte
	err := tx.QueryRowContext(ctx, grantQuery, due.workID, due.participantID, due.id).Scan(&digest)
	if errors.Is(err, sql.ErrNoRows) {
		plan.Status, plan.NextAtMs = workstate.PlanRevoked, 0
		return noWorkChange, nil
	}
	if err != nil {
		return noWorkChange, fmt.Errorf("check due local plan grant: %w", err)
	}
	// A waiting or running task is still the next action. Recheck shortly rather than accrue missed runs.
	if plan.LastItemID != "" {
		blocked, err := localPlanItemOpen(ctx, tx, due.workID, plan.LastItemID)
		if err != nil {
			return noWorkChange, err
		}
		if blocked {
			plan.NextAtMs = now + (30 * time.Second).Milliseconds()
			return noWorkChange, nil
		}
	}
	exec, err := prepare(due.workID, due.participantID, *plan)
	if err != nil {
		return noWorkChange, err
	}
	settled, err := s.applyInTx(ctx, tx, due.workID, exec.CommandID, exec.Fingerprint, exec.Apply, nil, nil)
	if err != nil {
		return noWorkChange, err
	}
	if !settled.receipt.Applied {
		plan.Status, plan.NextAtMs = workstate.PlanRevoked, 0
		return noWorkChange, nil
	}
	plan.RunCount++
	plan.LastItemID = exec.ItemID
	switch plan.Kind {
	case workstate.PlanOnce:
		plan.Status, plan.NextAtMs = workstate.PlanDone, 0
	case workstate.PlanRepeat:
		plan.NextAtMs = agentplan.AfterTurn(now, plan.IntervalMinutes)
	case workstate.PlanEvent:
		plan.NextAtMs = 0
	default:
		return noWorkChange, fmt.Errorf("invalid kind of persisted local plan")
	}
	return settled.change, nil
}

func localPlanItemOpen(ctx context.Context, tx *sql.Tx, workID, itemID string) (bool, error) {
	var state work.ItemState
	err := tx.QueryRowContext(ctx, `SELECT state FROM items WHERE work_id = ? AND id = ?`, workID, itemID).Scan(&state)
	if err != nil {
		return false, fmt.Errorf("inspect the previous scheduled task: %w", err)
	}
	switch state {
	case work.ItemDone, work.ItemFailed, work.ItemStopped, work.ItemSubmitted:
		return false, nil
	default:
		return true, nil
	}
}
