package worksqlite

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The exchanges between works (IMPL-072 A8): one row per exchange a work sent or received, written once; afterwards only its state moves forward
// along the life of an exchange, with the reason of a refusal and the task a request became (migration 0037; the title of the source task, migration 0039).
const (
	selectExchangesSQL = `SELECT id, out, peer_work_id, kind, text, source_item_id, author_id, reply_to, state, reason, item_id, at_ms, seq, source_title FROM work_exchanges WHERE work_id = ? ORDER BY position`
	insertExchangeSQL  = `INSERT INTO work_exchanges (work_id, position, id, out, peer_work_id, kind, text, source_item_id, author_id, reply_to, state, reason, item_id, at_ms, seq, source_title)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	updateExchangeSQL = `UPDATE work_exchanges SET state = ?, reason = ?, item_id = ?, text = ?, source_title = ? WHERE work_id = ? AND position = ?`
)

// scanExchange reads one exchange row.
func scanExchange(rows *sql.Rows) (work.Exchange, error) {
	var (
		x   work.Exchange
		out int64
	)
	if err := rows.Scan(&x.ID, &out, &x.PeerWorkID, &x.Kind, &x.Text, &x.SourceItemID, &x.AuthorID, &x.ReplyTo, &x.State, &x.Reason, &x.ItemID, &x.AtMs, &x.Seq, &x.SourceTitle); err != nil {
		return work.Exchange{}, fmt.Errorf("scan exchange: %w", err)
	}
	x.Out = out != 0
	return x, nil
}

// syncExchanges writes the exchanges that are new and the state of the ones that moved. An exchange is a record: a change of anything but its
// state, its reason and the task it became, a state that moves back or leaves a refusal, a task that is replaced, and the loss of an exchange are
// refused. The one exception is a pending exchange the audience closed (work.ConfirmExchange): it becomes refused and its words (text, title of
// the source task) are wiped, so they stay nowhere on the computer (migration 0040).
func syncExchanges(ctx context.Context, tx *sql.Tx, workID string, prev, next []work.Exchange) error {
	if len(prev) > len(next) {
		return fmt.Errorf("worksqlite: an exchange left work %q", workID)
	}
	for pos, x := range next {
		if pos >= len(prev) {
			if _, err := tx.ExecContext(ctx, insertExchangeSQL, workID, pos, x.ID, boolInt(x.Out), x.PeerWorkID, x.Kind, x.Text, x.SourceItemID, x.AuthorID, x.ReplyTo, x.State, x.Reason, x.ItemID, x.AtMs, x.Seq, x.SourceTitle); err != nil {
				return fmt.Errorf("insert exchange %q: %w", x.ID, err)
			}
			continue
		}
		p := prev[pos]
		if p == x {
			continue
		}
		same := x
		same.State, same.Reason, same.ItemID = p.State, p.Reason, p.ItemID
		if p.State == work.ExchangePending && x.State == work.ExchangeRefused && x.Text == "" && x.SourceTitle == "" {
			same.Text, same.SourceTitle = p.Text, p.SourceTitle
		}
		if same != p || !work.ExchangeMoves(p.State, x.State) || (p.ItemID != "" && p.ItemID != x.ItemID) {
			return fmt.Errorf("worksqlite: exchange %q changed; an exchange is written once and only its state moves forward afterwards", x.ID)
		}
		if _, err := tx.ExecContext(ctx, updateExchangeSQL, x.State, x.Reason, x.ItemID, x.Text, x.SourceTitle, workID, pos); err != nil {
			return fmt.Errorf("update exchange %q: %w", x.ID, err)
		}
	}
	return nil
}
