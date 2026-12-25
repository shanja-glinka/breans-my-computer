package worksqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/contract"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localdiscussionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/localdiscussion"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/discussion"
)

type localCycle struct {
	id      string
	trigger int64
	round   int
	state   discussion.State
	pending string
}

func discussionID(parts ...any) string {
	data, _ := json.Marshal(parts)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (d *discussionTxn) agents(ctx context.Context) ([]string, error) {
	return queryAll(ctx, d.tx, `SELECT id FROM local_discussion_members WHERE room=? AND kind='agent' AND revoked=0 ORDER BY id`,
		func(row *sql.Rows) (id string, err error) { err = row.Scan(&id); return }, d.Room)
}

func (d *discussionTxn) humanPost(ctx context.Context) (status, id string, err error) {
	agents, err := d.agents(ctx)
	if err != nil {
		return "", "", err
	}
	if target := d.Call.RecipientID; target != "" {
		if !slices.Contains(agents, target) {
			return "", "", localdiscussion.ErrInvalid
		}
		agents = []string{target}
	}
	id = discussionID("human", d.Room, d.Actor, d.ID)
	if _, err := d.tx.ExecContext(ctx, `UPDATE local_discussion_cycles SET state='superseded' WHERE room=? AND state IN ('round0','mutual')`, d.Room); err != nil {
		return "", "", err
	}
	if _, err := d.tx.ExecContext(ctx, `UPDATE local_discussion_tasks SET state='cancelled' WHERE room=? AND state IN ('queued','running')`, d.Room); err != nil {
		return "", "", err
	}
	message, err := d.tx.ExecContext(ctx, `INSERT INTO local_discussion_messages(room,id,actor,kind,text,recipient_id) VALUES(?,?,?,'human',?,?)`,
		d.Room, id, d.Actor, d.Call.Text, d.Call.RecipientID)
	if err != nil {
		return "", "", err
	}
	seq, err := message.LastInsertId()
	if err != nil {
		return "", "", err
	}
	// The transaction owns the accepted human sequence. Replayed commands returned their stored receipt above.
	event := threadcore.Event{ID: id, ThreadID: d.Room, Protocol: threadcore.ProtocolDiscussion, Origin: threadcore.OriginHuman, Epoch: seq}
	if discussion.Admit(event, seq, false) != threadcore.AdmissionStart {
		return "", "", localdiscussion.ErrInvalid
	}
	state := discussion.StateRound0
	if len(agents) == 0 {
		state = discussion.StateDone
	}
	if _, err := d.tx.ExecContext(ctx, `INSERT INTO local_discussion_cycles(room,id,trigger_seq,round,state) VALUES(?,?,?,0,?)`, d.Room, id, seq, state); err != nil {
		return "", "", err
	}
	if len(agents) != 0 {
		queued, err := d.stageRound(ctx, id, 0, agents)
		if err != nil {
			return "", "", err
		}
		if !queued {
			return "posted_waiting_capacity", id, nil
		}
	}
	return "posted", id, nil
}

func (d *discussionTxn) queueTurn(ctx context.Context, cycleID, agentID string, round, attempt int, correction string) error {
	id := discussionID("turn", d.Room, cycleID, agentID, round, attempt)
	_, err := d.tx.ExecContext(ctx, `INSERT INTO local_discussion_tasks(room,id,cycle_id,actor,round,attempt,state,deadline_ms,correction)
VALUES(?,?,?,?,?,?,'queued',?,?)`, d.Room, id, cycleID, agentID, round, attempt, d.now+localdiscussion.RoundWindow.Milliseconds(), correction)
	return err
}

func (d *discussionTxn) latestCycle(ctx context.Context) (c localCycle, err error) {
	err = d.tx.QueryRowContext(ctx, `SELECT id,trigger_seq,round,state,pending_agents FROM local_discussion_cycles WHERE room=? ORDER BY trigger_seq DESC LIMIT 1`,
		d.Room).Scan(&c.id, &c.trigger, &c.round, &c.state, &c.pending)
	return c, err
}

func (d *discussionTxn) advance(ctx context.Context) error {
	c, err := d.latestCycle(ctx)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !discussion.IsOpen(c.state) {
		return nil
	}
	if err != nil {
		return err
	}
	if c.pending != "" {
		return d.resumePendingRound(ctx, c)
	}
	attempts, err := queryAll(ctx, d.tx, `SELECT actor,round,state FROM local_discussion_tasks WHERE room=? AND cycle_id=?`,
		func(row *sql.Rows) (a discussion.Attempt, err error) {
			err = row.Scan(&a.ParticipantID, &a.Round, &a.State)
			return
		}, d.Room, c.id)
	if err != nil {
		return err
	}
	var current []discussion.Attempt
	for _, a := range attempts {
		if a.Round == c.round {
			current = append(current, a)
		}
	}
	if !discussion.RoundComplete(current) {
		return nil
	}
	round, state, mutual := discussion.NextRound(c.round, d.rLimit, current)
	var nextAgents []string
	if mutual {
		agents, err := d.agents(ctx)
		if err != nil {
			return err
		}
		action := discussion.MutualAction(attempts, current, agents)
		if action.Kind == threadcore.ActionFinish {
			round, state = c.round, discussion.StateDone
		}
		nextAgents = action.Participants
	}
	if _, err := d.tx.ExecContext(ctx, `UPDATE local_discussion_cycles SET round=?,state=? WHERE room=? AND id=?`, round, state, d.Room, c.id); err != nil {
		return err
	}
	if len(nextAgents) != 0 {
		_, err = d.stageRound(ctx, c.id, round, nextAgents)
	}
	return err
}

func (d *discussionTxn) claimTurn(ctx context.Context) (localdiscussionv1.Answer, error) {
	_, err := d.tx.ExecContext(ctx, `UPDATE local_discussion_tasks SET state='timeout' WHERE room=?
AND ((state='running' AND lease_until_ms<=?) OR (state='queued' AND deadline_ms<=?))`, d.Room, d.now, d.now)
	if err != nil {
		return localdiscussionv1.Answer{}, err
	}
	if err := d.advance(ctx); err != nil {
		return localdiscussionv1.Answer{}, err
	}
	var task localdiscussionv1.Task
	var state discussion.AttemptState
	err = d.tx.QueryRowContext(ctx, `SELECT id,cycle_id,round,lease_until_ms,correction,state FROM local_discussion_tasks
WHERE room=? AND actor=? AND claim_id=?`, d.Room, d.Actor, d.ID).
		Scan(&task.ID, &task.CycleID, &task.Round, &task.LeaseUntilMS, &task.Correction, &state)
	replay := err == nil
	if replay && state != discussion.AttemptRunning {
		return localdiscussionv1.Answer{Status: "claim_ended"}, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = d.tx.QueryRowContext(ctx, `SELECT id,cycle_id,round,deadline_ms,correction FROM local_discussion_tasks t
WHERE room=? AND actor=? AND state='queued' AND NOT EXISTS (
SELECT 1 FROM local_discussion_tasks r WHERE r.room=t.room AND r.actor=t.actor AND r.state='running'
UNION ALL SELECT 1 FROM local_discussion_plans p WHERE p.room=t.room AND p.actor=t.actor AND p.state='leased' AND p.lease_until_ms>?
) ORDER BY round,attempt,id LIMIT 1`, d.Room, d.Actor, d.now).
			Scan(&task.ID, &task.CycleID, &task.Round, &task.LeaseUntilMS, &task.Correction)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return localdiscussionv1.Answer{Status: "idle"}, nil
	}
	if err != nil {
		return localdiscussionv1.Answer{}, err
	}
	if !replay {
		task.LeaseUntilMS = min(task.LeaseUntilMS, d.now+localdiscussion.LeaseWindow.Milliseconds())
		if _, err := d.tx.ExecContext(ctx, `UPDATE local_discussion_tasks SET state='running',claim_id=?,lease_until_ms=? WHERE room=? AND id=?`,
			d.ID, task.LeaseUntilMS, d.Room, task.ID); err != nil {
			return localdiscussionv1.Answer{}, err
		}
	}
	task.ClaimID, task.RLeft = d.ID, discussion.RemainingRounds(task.Round, d.rLimit)
	need := discussion.ContextFor(d.Room, task.CycleID, task.Round)
	task.History, err = d.history(ctx, need.UpToEventID, need.MaxRound, 0)
	return localdiscussionv1.Answer{Status: "claimed", Replayed: replay, Task: &task}, err
}

func (d *discussionTxn) completeTurn(ctx context.Context) (status, id string, err error) {
	var cycleID string
	var round, attempt int
	var attemptState discussion.AttemptState
	var cycleState discussion.State
	var lease sql.NullInt64
	var claim sql.NullString
	err = d.tx.QueryRowContext(ctx, `
SELECT t.cycle_id,t.round,t.attempt,t.state,t.lease_until_ms,t.claim_id,c.state FROM local_discussion_tasks t
JOIN local_discussion_cycles c ON c.room=t.room AND c.id=t.cycle_id WHERE t.room=? AND t.id=? AND t.actor=?`,
		d.Room, d.Call.TaskID, d.Actor).Scan(&cycleID, &round, &attempt, &attemptState, &lease, &claim, &cycleState)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", localdiscussion.ErrUnauthorized
	}
	if err != nil {
		return "", "", err
	}
	if attemptState != discussion.AttemptRunning || claim.String != d.Call.ClaimID || !lease.Valid || lease.Int64 <= d.now ||
		discussion.Disposition(attemptState, cycleState) != threadcore.DispositionJudge {
		return "", "", localdiscussion.ErrConflict
	}
	parsed, violation := contract.Parse(d.Call.Result)
	state := discussion.AttemptAbstained
	switch {
	case violation != nil:
		state = discussion.AttemptInvalid
		if discussion.MayRetry(attempt) {
			reason := []rune(violation.Error())
			reason = reason[:min(len(reason), 512)]
			if err := d.queueTurn(ctx, cycleID, d.Actor, round, attempt+1, string(reason)); err != nil {
				return "", "", err
			}
		}
	case !parsed.Abstain:
		state = discussion.AttemptAccepted
		id = discussionID("reply", d.Room, d.Call.TaskID)
		recipient, err := d.replyRecipient(ctx, parsed.PublicReply.Addressee)
		if err != nil {
			return "", "", err
		}
		parsed.PublicReply.Addressee = recipient
		meta, err := json.Marshal(parsed.PublicReply)
		if err != nil {
			return "", "", err
		}
		if _, err := d.tx.ExecContext(ctx, `INSERT INTO local_discussion_messages(room,id,actor,kind,text,recipient_id,cycle_id,round,reply_meta)
VALUES(?,?,?,'agent',?,?,?,?,?)`, d.Room, id, d.Actor, parsed.PublicReply.Text, recipient, cycleID, round, string(meta)); err != nil {
			return "", "", err
		}
	}
	if violation == nil {
		pos, err := json.Marshal(parsed.Position)
		if err != nil {
			return "", "", err
		}
		var messageID any
		if id != "" {
			messageID = id
		}
		if _, err := d.tx.ExecContext(ctx, `INSERT INTO local_discussion_positions(room,task_id,message_id,value) VALUES(?,?,?,?)`, d.Room, d.Call.TaskID, messageID, string(pos)); err != nil {
			return "", "", err
		}
	}
	if _, err := d.tx.ExecContext(ctx, `UPDATE local_discussion_tasks SET state=? WHERE room=? AND id=?`, state, d.Room, d.Call.TaskID); err != nil {
		return "", "", err
	}
	if err := d.advance(ctx); err != nil {
		return "", "", fmt.Errorf("advance local Discussion: %w", err)
	}
	return string(state), id, nil
}

func (d *discussionTxn) replyRecipient(ctx context.Context, id string) (string, error) {
	if !localdiscussion.ValidID(id) {
		return "", nil
	}
	var known string
	err := d.tx.QueryRowContext(ctx, `SELECT id FROM local_discussion_members WHERE room=? AND id=? AND revoked=0`, d.Room, id).Scan(&known)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return known, err
}

func (d *discussionTxn) resumePendingRound(ctx context.Context, c localCycle) error {
	var pending []string
	if err := json.Unmarshal([]byte(c.pending), &pending); err != nil {
		return err
	}
	agents, err := d.agents(ctx)
	if err != nil {
		return err
	}
	pending = slices.DeleteFunc(pending, func(id string) bool { return !slices.Contains(agents, id) })
	if len(pending) == 0 {
		_, err = d.tx.ExecContext(ctx, `UPDATE local_discussion_cycles SET state='done',pending_agents='' WHERE room=? AND id=?`, d.Room, c.id)
		return err
	}
	_, err = d.stageRound(ctx, c.id, c.round, pending)
	return err
}

// stageRound reserves a complete launch set before writing ready tasks. The accepted human contribution keeps its receipt
// while an unavailable execution slot holds the launch set on the cycle.
func (d *discussionTxn) stageRound(ctx context.Context, cycleID string, round int, agents []string) (bool, error) {
	var owned, installed int
	err := d.tx.QueryRowContext(ctx, `
SELECT count(*) FILTER(WHERE r.owner_id=?),count(*) FROM local_discussion_tasks t
JOIN local_discussions r ON r.id=t.room
WHERE (t.state='queued' AND t.deadline_ms>?) OR (t.state='running' AND t.lease_until_ms>?)`,
		d.owner, d.now, d.now).Scan(&owned, &installed)
	if err != nil {
		return false, err
	}
	const ownerLimit = workstate.TimerPendingPerOwnerLimit
	ready := owned+len(agents) <= ownerLimit && installed+len(agents) <= 2*ownerLimit
	pending := ""
	if ready {
		for _, id := range agents {
			if err := d.queueTurn(ctx, cycleID, id, round, 1, ""); err != nil {
				return false, err
			}
		}
	} else {
		body, err := json.Marshal(agents)
		if err != nil {
			return false, err
		}
		pending = string(body)
	}
	_, err = d.tx.ExecContext(ctx, `UPDATE local_discussion_cycles SET pending_agents=? WHERE room=? AND id=?`, pending, d.Room, cycleID)
	return ready, err
}
