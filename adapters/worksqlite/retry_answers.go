package worksqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
)

// kindRetryAnswer is the kind of the event that tells Core a task which failed before the update may start again (tellRetryableTasks). It is no domain
// transition, and Core takes it as any event of a kind it does not know: by the item it carries.
const kindRetryAnswer = "item_retry_answer"

const (
	failedTaskWorksSQL = `SELECT id FROM works WHERE stopped_seq = 0
		AND EXISTS (SELECT 1 FROM items WHERE items.work_id = works.id AND items.state = 'failed' AND items.kind IN ('', 'task'))`
	itemEventTimeSQL = `SELECT at FROM events WHERE work_id = ? ORDER BY item_id = ? DESC, seq DESC LIMIT 1`
	setNextSeqSQL    = `UPDATE works SET next_seq = ? WHERE id = ?`
)

// tellRetryableTasks adds to the journal, for every task that failed before this schema and may start again, one event with the task as it is and
// that answer (itemIn). Core learns the answer from the journal alone, the journal was confirmed without it, and a task that does not change makes no
// other event. It runs in the transaction of the step that adds the retry, so the events are written once. A projection baseline would carry the
// answer too, but Core would then read every text and attempt of the work anew, with the time of the update for their own. The event keeps the
// time of the last event of the task, because nothing happened to it since.
func tellRetryableTasks(ctx context.Context, tx *sql.Tx) error {
	ids, err := queryAll(ctx, tx, failedTaskWorksSQL, scanProjectPathValue)
	if err != nil {
		return err
	}
	for _, id := range ids {
		s, _, err := loadState(ctx, tx, id)
		if err != nil {
			return err
		}
		next := s.NextSeq
		for pos, it := range s.Items {
			if retryable, _ := s.Retryable(it.ID); !retryable {
				continue
			}
			var at string
			err := tx.QueryRowContext(ctx, itemEventTimeSQL, id, it.ID).Scan(&at)
			if errors.Is(err, sql.ErrNoRows) {
				// A work without a journal has nothing at Core to correct.
				break
			}
			if err != nil {
				return fmt.Errorf("read the last event of item %q: %w", it.ID, err)
			}
			sp := emptyStatePayload()
			sp.Items = append(sp.Items, itemIn(s, pos, false))
			payload, err := json.Marshal(sp)
			if err != nil {
				return fmt.Errorf("encode the retry answer of item %q: %w", it.ID, err)
			}
			if err := appendJournalRow(ctx, tx, id, journalRow{Seq: next, Kind: kindRetryAnswer, ItemID: it.ID, Origin: string(threadcore.OriginSystem), At: at, Payload: payload}); err != nil {
				return err
			}
			next++
		}
		if next == s.NextSeq {
			continue
		}
		if _, err := tx.ExecContext(ctx, setNextSeqSQL, next, id); err != nil {
			return fmt.Errorf("advance sequence of work %q: %w", id, err)
		}
	}
	return nil
}
