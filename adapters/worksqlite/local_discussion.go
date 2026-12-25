package worksqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localdiscussionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/localdiscussion"
)

type discussionTxn struct {
	tx *sql.Tx
	localdiscussion.Command
	now                int64
	owner, kind, title string
	rLimit             int
	planUntil          int64
	planMaxRuns        int
	planEventKey       string
}

// ApplyLocalDiscussion settles a local Discussion action atomically with its receipts and effects.
func (s *Store) ApplyLocalDiscussion(ctx context.Context, cmd localdiscussion.Command) (localdiscussionv1.Answer, error) {
	tx, err := beginPlanTx(ctx, s.db)
	if err != nil {
		return localdiscussionv1.Answer{}, err
	}
	defer func() { _ = tx.Rollback() }()
	d := discussionTxn{tx: tx, Command: cmd, now: s.clock.Now().UnixMilli()}
	out, err := d.run(ctx)
	if err != nil {
		return localdiscussionv1.Answer{}, err
	}
	if err := tx.Commit(); err != nil {
		return localdiscussionv1.Answer{}, fmt.Errorf("commit local Discussion: %w", err)
	}
	return out, nil
}

func (d *discussionTxn) run(ctx context.Context) (localdiscussionv1.Answer, error) {
	var created bool
	if d.Call.Action == "create" {
		var err error
		created, err = d.bootstrap(ctx)
		if err != nil {
			return localdiscussionv1.Answer{}, err
		}
	}
	if err := d.authorize(ctx); err != nil {
		return localdiscussionv1.Answer{}, err
	}
	switch d.Call.Action {
	case "plan_status":
		plan, err := d.planStatus(ctx, d.Call.PlanID)
		return localdiscussionv1.Answer{Status: "observed", Plan: plan}, err
	case "view":
		if d.kind != "human" {
			return localdiscussionv1.Answer{}, localdiscussion.ErrUnauthorized
		}
		return d.view(ctx)
	case "claim_turn", "claim_plan":
		if d.kind != "agent" {
			return localdiscussionv1.Answer{}, localdiscussion.ErrUnauthorized
		}
		if d.Call.Action == "claim_turn" {
			return d.claimTurn(ctx)
		}
		return d.claimPlan(ctx)
	}
	if out, found, err := d.replay(ctx); err != nil || found {
		return out, err
	}
	if d.Call.Action == "create" && !created {
		return localdiscussionv1.Answer{}, localdiscussion.ErrConflict
	}
	status, id, err := d.mutate(ctx)
	if err != nil {
		return localdiscussionv1.Answer{}, err
	}
	out := localdiscussionv1.Answer{Status: status, ID: id}
	switch d.Call.Action {
	case "schedule", "quiet", "cancel_plan", "signal":
		out.Plan, err = d.planStatus(ctx, id)
		if err != nil {
			return localdiscussionv1.Answer{}, err
		}
	}
	body, err := json.Marshal(out)
	if err != nil {
		return localdiscussionv1.Answer{}, err
	}
	_, err = d.tx.ExecContext(ctx, `INSERT INTO local_discussion_receipts(room,actor,command_id,digest,body) VALUES(?,?,?,?,?)`,
		d.Room, d.Actor, d.ID, d.Fingerprint[:], string(body))
	return out, err
}

func (d *discussionTxn) bootstrap(ctx context.Context) (bool, error) {
	inserted, err := d.tx.ExecContext(ctx, `INSERT INTO local_discussions(id,owner_id,title,r_limit) VALUES(?,?,?,?) ON CONFLICT DO NOTHING`,
		d.Room, d.Actor, d.Call.Title, d.Call.RLimit)
	if err != nil {
		return false, err
	}
	n, err := inserted.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	_, err = d.tx.ExecContext(ctx, `INSERT INTO local_discussion_members(room,id,kind,token_digest) VALUES(?,?,'human',?)`,
		d.Room, d.Actor, d.Secret[:])
	return err == nil, err
}

func (d *discussionTxn) authorize(ctx context.Context) error {
	var secret []byte
	err := d.tx.QueryRowContext(ctx, `
SELECT r.owner_id,r.r_limit,r.title,m.kind,m.token_digest,m.plan_until_ms,m.plan_max_runs,m.plan_event_key
FROM local_discussions r JOIN local_discussion_members m ON m.room=r.id
WHERE r.id=? AND m.id=? AND m.revoked=0`, d.Room, d.Actor).Scan(&d.owner, &d.rLimit, &d.title, &d.kind, &secret, &d.planUntil, &d.planMaxRuns, &d.planEventKey)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !bytes.Equal(secret, d.Secret[:])) {
		return localdiscussion.ErrUnauthorized
	}
	return err
}

func (d *discussionTxn) replay(ctx context.Context) (out localdiscussionv1.Answer, found bool, err error) {
	var digest, body []byte
	err = d.tx.QueryRowContext(ctx, `SELECT digest,body FROM local_discussion_receipts WHERE room=? AND actor=? AND command_id=?`,
		d.Room, d.Actor, d.ID).Scan(&digest, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return out, false, nil
	}
	if err != nil {
		return out, false, err
	}
	if !bytes.Equal(digest, d.Fingerprint[:]) {
		return out, true, localdiscussion.ErrConflict
	}
	err = json.Unmarshal(body, &out)
	out.Replayed = true
	return out, true, err
}

func (d *discussionTxn) mutate(ctx context.Context) (status, id string, err error) {
	switch d.Call.Action {
	case "create":
		return "created", d.Room, nil
	case "grant", "revoke":
		if d.owner != d.Actor || d.Call.MemberID == d.owner {
			return "", "", localdiscussion.ErrUnauthorized
		}
		if d.Call.Action == "grant" {
			return "granted", d.Call.MemberID, d.grant(ctx)
		}
		return "revoked", d.Call.MemberID, d.revoke(ctx)
	case "signal":
		if d.owner != d.Actor || d.kind != "human" {
			return "", "", localdiscussion.ErrUnauthorized
		}
		return "signaled", d.Call.PlanID, d.signalPlan(ctx)
	case "human_post":
		if d.kind != "human" {
			return "", "", localdiscussion.ErrUnauthorized
		}
		return d.humanPost(ctx)
	default:
		if d.kind != "agent" {
			return "", "", localdiscussion.ErrUnauthorized
		}
		switch d.Call.Action {
		case "complete_turn":
			return d.completeTurn(ctx)
		case "schedule":
			return "scheduled", d.Call.PlanID, d.schedule(ctx)
		case "quiet", "cancel_plan":
			return d.finishPlan(ctx)
		default:
			return "", "", localdiscussion.ErrInvalid
		}
	}
}

func (d *discussionTxn) grant(ctx context.Context) error {
	if until := d.Call.PlanUntilMS; until != 0 && (until <= d.now || until-d.now > localdiscussion.MaxSchedule.Milliseconds()) {
		return localdiscussion.ErrInvalid
	}
	res, err := d.tx.ExecContext(ctx, `
INSERT INTO local_discussion_members(room,id,kind,token_digest,plan_until_ms,plan_max_runs,plan_event_key)
SELECT ?,?,?,?,?,?,? WHERE (SELECT COUNT(*) FROM local_discussion_members WHERE room=?) < ? ON CONFLICT DO NOTHING`,
		d.Room, d.Call.MemberID, d.Call.MemberKind, d.MemberSecret[:], d.Call.PlanUntilMS, max(1, d.Call.PlanMaxRuns), d.Call.EventKey, d.Room, localdiscussion.MaxMembers)
	return discussionAffected(res, err)
}

func (d *discussionTxn) revoke(ctx context.Context) error {
	updated, err := d.tx.ExecContext(ctx, `UPDATE local_discussion_members SET revoked=1 WHERE room=? AND id=?`, d.Room, d.Call.MemberID)
	if err := discussionAffected(updated, err); err != nil {
		return err
	}
	_, err = d.tx.ExecContext(ctx, `UPDATE local_discussion_plans SET state='cancelled' WHERE room=? AND actor=? AND state IN ('waiting_event','planned','leased')`, d.Room, d.Call.MemberID)
	if err != nil {
		return err
	}
	_, err = d.tx.ExecContext(ctx, `UPDATE local_discussion_tasks SET state='cancelled' WHERE room=? AND actor=? AND state IN ('queued','running')`, d.Room, d.Call.MemberID)
	if err != nil {
		return err
	}
	return d.advance(ctx)
}

func discussionAffected(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return localdiscussion.ErrConflict
	}
	return nil
}
