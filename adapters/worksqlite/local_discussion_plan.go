package worksqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localdiscussionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/localdiscussion"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

func (d *discussionTxn) expirePlans(ctx context.Context) error {
	_, err := d.tx.ExecContext(ctx, `UPDATE local_discussion_plans SET state='expired' WHERE room=? AND actor=?
AND ((state IN ('waiting_event','planned') AND expires_ms<=?) OR (state='leased' AND lease_until_ms<=?))`, d.Room, d.Actor, d.now, d.now)
	return err
}

func (d *discussionTxn) schedule(ctx context.Context) error {
	c := d.Call
	runs := max(1, c.PlanMaxRuns)
	if d.planUntil <= d.now || runs > d.planMaxRuns {
		return localdiscussion.ErrUnauthorized
	}
	kind, state, arm := c.PlanKind, "planned", ""
	var due any
	if kind == "event" {
		if c.EventKey != d.planEventKey {
			return localdiscussion.ErrUnauthorized
		}
		state, arm = "waiting_event", discussionID("event-arm", d.Room, c.PlanID, 1)
	} else {
		if c.DueMS <= d.now || c.DueMS >= d.planUntil {
			return localdiscussion.ErrUnauthorized
		}
		due = c.DueMS
		if kind == "" {
			kind = "once"
		}
	}
	if err := d.expirePlans(ctx); err != nil {
		return err
	}
	if err := checkLocalScheduleBudget(ctx, d.tx, d.owner, d.now); err != nil {
		if errors.Is(err, workstate.ErrTimerLimit) {
			return localdiscussion.ErrCapacity
		}
		return err
	}
	res, err := d.tx.ExecContext(ctx, `INSERT INTO local_discussion_plans(room,id,actor,instructions,kind,interval_ms,max_runs,event_key,arm_id,due_ms,expires_ms,state)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`, d.Room, c.PlanID, d.Actor, c.Text, kind, (time.Duration(c.IntervalMinutes) * time.Minute).Milliseconds(),
		runs, c.EventKey, arm, due, d.planUntil, state)
	return discussionAffected(res, err)
}

func (d *discussionTxn) claimPlan(ctx context.Context) (localdiscussionv1.Answer, error) {
	if d.planUntil <= d.now {
		return localdiscussionv1.Answer{}, localdiscussion.ErrUnauthorized
	}
	if err := d.expirePlans(ctx); err != nil {
		return localdiscussionv1.Answer{}, err
	}
	var task localdiscussionv1.Task
	var state string
	var runSeq int
	var lease sql.NullInt64
	err := d.tx.QueryRowContext(ctx, `
SELECT p.id,p.instructions,p.lease_until_ms,p.state,h.run_seq FROM local_discussion_plan_claims h
JOIN local_discussion_plans p ON p.room=h.room AND p.id=h.plan_id
WHERE h.room=? AND h.actor=? AND h.claim_id=?`, d.Room, d.Actor, d.ID).Scan(&task.ID, &task.Instructions, &lease, &state, &runSeq)
	replay := err == nil
	if replay {
		var current sql.NullString
		if err := d.tx.QueryRowContext(ctx, `SELECT claim_id FROM local_discussion_plans WHERE room=? AND id=?`, d.Room, task.ID).Scan(&current); err != nil {
			return localdiscussionv1.Answer{}, err
		}
		if state != "leased" || current.String != d.ID {
			return localdiscussionv1.Answer{Status: "claim_ended"}, nil
		}
		task.LeaseUntilMS = lease.Int64
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = d.tx.QueryRowContext(ctx, `SELECT id,instructions,expires_ms,completed_runs+1 FROM local_discussion_plans p
WHERE room=? AND actor=? AND state='planned' AND due_ms<=? AND NOT EXISTS (
SELECT 1 FROM local_discussion_tasks t WHERE t.room=p.room AND t.actor=p.actor AND
(t.state='queued' AND t.deadline_ms>? OR t.state='running' AND t.lease_until_ms>?)
) ORDER BY due_ms,id LIMIT 1`, d.Room, d.Actor, d.now, d.now, d.now).Scan(&task.ID, &task.Instructions, &task.LeaseUntilMS, &runSeq)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return localdiscussionv1.Answer{Status: "idle"}, nil
	}
	if err != nil {
		return localdiscussionv1.Answer{}, err
	}
	if !replay {
		task.LeaseUntilMS = min(task.LeaseUntilMS, d.now+localdiscussion.LeaseWindow.Milliseconds())
		if _, err := d.tx.ExecContext(ctx, `UPDATE local_discussion_plans SET state='leased',claim_id=?,lease_until_ms=? WHERE room=? AND id=?`,
			d.ID, task.LeaseUntilMS, d.Room, task.ID); err != nil {
			return localdiscussionv1.Answer{}, err
		}
		if _, err := d.tx.ExecContext(ctx, `INSERT INTO local_discussion_plan_claims(room,plan_id,actor,run_seq,claim_id) VALUES(?,?,?,?,?)`,
			d.Room, task.ID, d.Actor, runSeq, d.ID); err != nil {
			return localdiscussionv1.Answer{}, err
		}
	}
	task.ClaimID = d.ID
	return localdiscussionv1.Answer{Status: "claimed", Replayed: replay, Task: &task}, nil
}

func (d *discussionTxn) finishPlan(ctx context.Context) (status, id string, err error) {
	if d.Call.Action == "quiet" {
		return "quiet", d.Call.PlanID, d.quietPlan(ctx)
	}
	res, err := d.tx.ExecContext(ctx, `UPDATE local_discussion_plans SET state='cancelled' WHERE room=? AND id=? AND actor=? AND state IN ('waiting_event','planned')`,
		d.Room, d.Call.PlanID, d.Actor)
	return "cancelled", d.Call.PlanID, discussionAffected(res, err)
}

func (d *discussionTxn) quietPlan(ctx context.Context) error {
	if d.planUntil <= d.now {
		return localdiscussion.ErrUnauthorized
	}
	var kind string
	var done, limit int
	var interval, expires int64
	err := d.tx.QueryRowContext(ctx, `
SELECT kind,completed_runs,max_runs,interval_ms,expires_ms FROM local_discussion_plans
WHERE room=? AND id=? AND actor=? AND state='leased' AND claim_id=? AND lease_until_ms>?`,
		d.Room, d.Call.PlanID, d.Actor, d.Call.ClaimID, d.now).Scan(&kind, &done, &limit, &interval, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return localdiscussion.ErrConflict
	}
	if err != nil {
		return err
	}
	done++
	state, arm := "quiet", ""
	var due any
	if done < limit {
		switch kind {
		case "repeat":
			if next := d.now + interval; next < expires {
				state, due = "planned", next
			} else {
				state = "expired"
			}
		case "event":
			state, arm = "waiting_event", discussionID("event-arm", d.Room, d.Call.PlanID, done+1)
		}
	}
	_, err = d.tx.ExecContext(ctx, `UPDATE local_discussion_plans SET state=?,completed_runs=?,due_ms=?,arm_id=?,claim_id=NULL,lease_until_ms=NULL WHERE room=? AND id=?`,
		state, done, due, arm, d.Room, d.Call.PlanID)
	return err
}

func (d *discussionTxn) signalPlan(ctx context.Context) error {
	res, err := d.tx.ExecContext(ctx, `UPDATE local_discussion_plans SET state='planned',due_ms=?
WHERE room=? AND id=? AND state='waiting_event' AND event_key=? AND arm_id=? AND expires_ms>?
AND EXISTS (SELECT 1 FROM local_discussion_members m WHERE m.room=local_discussion_plans.room AND m.id=local_discussion_plans.actor
AND m.revoked=0 AND m.plan_until_ms>? AND m.plan_event_key=local_discussion_plans.event_key)`,
		d.now, d.Room, d.Call.PlanID, d.Call.EventKey, d.Call.ArmID, d.now, d.now)
	return discussionAffected(res, err)
}

func (d *discussionTxn) planStatus(ctx context.Context, id string) (*localdiscussionv1.Plan, error) {
	var p localdiscussionv1.Plan
	var actor string
	var activeUntil int64
	err := d.tx.QueryRowContext(ctx, `
SELECT id,actor,state,kind,event_key,arm_id,COALESCE(due_ms,0),expires_ms,completed_runs,max_runs,COALESCE(lease_until_ms,expires_ms)
FROM local_discussion_plans WHERE room=? AND id=?`, d.Room, id).
		Scan(&p.ID, &actor, &p.State, &p.Kind, &p.EventKey, &p.ArmID, &p.DueMS, &p.ExpiresMS, &p.CompletedRuns, &p.MaxRuns, &activeUntil)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && d.Actor != actor && d.Actor != d.owner) {
		return nil, localdiscussion.ErrUnauthorized
	}
	if err == nil && activeUntil <= d.now && (p.State == "waiting_event" || p.State == "planned" || p.State == "leased") {
		p.State = "expired"
	}
	return &p, err
}
