package worksqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/localdiscussionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/localdiscussion"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/discussion"
)

const localDiscussionMessages = `SELECT seq,id,actor,kind,text,recipient_id,COALESCE(cycle_id,''),round,COALESCE(reply_meta,'') FROM local_discussion_messages`

func scanDiscussionMessage(row *sql.Rows) (m localdiscussionv1.Message, err error) {
	var meta string
	err = row.Scan(&m.Seq, &m.ID, &m.ActorID, &m.Kind, &m.Text, &m.RecipientID, &m.CycleID, &m.Round, &meta)
	m.PublicReply = json.RawMessage(meta)
	return m, err
}

func (d *discussionTxn) history(ctx context.Context, cycleID string, round int, after int64) ([]localdiscussionv1.Message, error) {
	if cycleID == "" {
		return queryAll(ctx, d.tx, localDiscussionMessages+` WHERE room=? AND seq>? ORDER BY seq LIMIT ?`,
			scanDiscussionMessage, d.Room, after, localdiscussion.MaxPage)
	}
	history, err := queryAll(ctx, d.tx, localDiscussionMessages+` WHERE room=?
AND (seq <= (SELECT trigger_seq FROM local_discussion_cycles WHERE room=? AND id=?) OR (cycle_id=? AND round<?))
ORDER BY seq DESC LIMIT ?`, scanDiscussionMessage, d.Room, d.Room, cycleID, cycleID, round, localdiscussion.MaxPage)
	for a, b := 0, len(history)-1; a < b; a, b = a+1, b-1 {
		history[a], history[b] = history[b], history[a]
	}
	return history, err
}

func (d *discussionTxn) view(ctx context.Context) (localdiscussionv1.Answer, error) {
	messages, err := d.history(ctx, "", 0, d.Call.After)
	if err != nil {
		return localdiscussionv1.Answer{}, err
	}
	out := localdiscussionv1.Snapshot{Title: d.title, Messages: messages, Through: d.Call.After}
	if len(messages) > 0 {
		out.Through = messages[len(messages)-1].Seq
	}
	c, err := d.latestCycle(ctx)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return localdiscussionv1.Answer{}, err
	}
	if err == nil {
		out.CycleID, out.State, out.Round, out.RLeft = c.id, string(c.state), c.round, discussion.RemainingRounds(c.round, d.rLimit)
		out.WaitingCapacity = c.pending != ""
	}
	out.Positions, err = queryAll(ctx, d.tx, `
SELECT t.actor,t.cycle_id,t.id,COALESCE(p.message_id,''),t.round,p.value FROM local_discussion_positions p
JOIN local_discussion_tasks t ON t.room=p.room AND t.id=p.task_id WHERE p.room=?
AND t.rowid IN (SELECT MAX(recent.rowid) FROM local_discussion_tasks recent
JOIN local_discussion_positions pos ON pos.room=recent.room AND pos.task_id=recent.id
WHERE recent.room=p.room AND pos.message_id IS NOT NULL GROUP BY recent.actor)
ORDER BY t.actor`, scanDiscussionPosition, d.Room)
	if err != nil {
		return localdiscussionv1.Answer{}, err
	}
	out.RecentPositions, err = queryAll(ctx, d.tx, `
SELECT t.actor,t.cycle_id,t.id,COALESCE(p.message_id,''),t.round,p.value FROM local_discussion_positions p
JOIN local_discussion_tasks t ON t.room=p.room AND t.id=p.task_id WHERE p.room=?
ORDER BY t.rowid DESC LIMIT ?`, scanDiscussionPosition, d.Room, localdiscussion.MaxPage)
	return localdiscussionv1.Answer{Status: "observed", Snapshot: &out}, err
}

func scanDiscussionPosition(row *sql.Rows) (p localdiscussionv1.Position, err error) {
	var value string
	err = row.Scan(&p.AgentID, &p.CycleID, &p.TaskID, &p.MessageID, &p.Round, &value)
	p.Value = json.RawMessage(value)
	return p, err
}
