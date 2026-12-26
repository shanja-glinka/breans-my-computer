package worksqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// SetProjectMemory records the protocol Core confirmed when this Work registered.
func (s *Store) SetProjectMemory(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE works SET project_memory=1 WHERE id=? AND project_memory=0", id)
	return err
}

// ProjectMemoryEnabled rules out a Work with no known repository or no compatible peer before asking Core about its audience.
func (s *Store) ProjectMemoryEnabled(ctx context.Context, id string) bool {
	var ok bool
	return s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM works w JOIN work_resource r ON w.id=r.work_id WHERE w.id=? AND w.project_memory=1 AND r.repo_ino<>0)`, id).Scan(&ok) == nil && ok
}

// projectConditionsSQL ranks removals before applying the age and size limits, so an old entry cannot reappear.
const projectConditionsSQL = `WITH ranked AS (
 SELECT d.*, max(d.at_ms,d.removed_at_ms) AS stamp,
 row_number() OVER (PARTITION BY d.condition_key ORDER BY max(d.at_ms,d.removed_at_ms) DESC,d.removed DESC,d.rowid DESC) AS priority
 FROM work_decisions d
 JOIN works w ON w.id=d.work_id AND w.owner_id=d.owner_id
 JOIN work_resource r ON r.work_id=w.id
 JOIN work_resource current ON current.work_id=? AND current.repo_dev=r.repo_dev AND current.repo_ino=r.repo_ino
 WHERE d.kind='done_when' AND d.owner_id=? AND w.project_memory=1
)
SELECT ` + decisionFields + ` FROM ranked WHERE priority=1 AND (removed_by='owner' OR (removed=0 AND at_ms>=?))
ORDER BY stamp DESC,condition_key`

// readProjectConditions reads the owner's current project journal on the same connection as the transition.
func readProjectConditions(ctx context.Context, tx *sql.Tx, st work.State) error {
	id, owner := st.Work.ID, st.Work.OwnerID
	read, ok := workstate.ProjectReadFor(ctx, id)
	if !ok || owner == "" || st.Resource == nil || st.Resource.Facts.RepoIno == 0 {
		return nil
	}
	var enabled bool
	if err := tx.QueryRowContext(ctx, "SELECT project_memory FROM works WHERE id=?", id).Scan(&enabled); err != nil || !enabled {
		return err
	}
	m := work.ProjectMemoryInput{OwnerID: owner, Title: work.NoteWorkTitle(st), NowMs: read.NowMs}
	list, err := queryAll(ctx, tx, projectConditionsSQL, scanDecision, id, owner, read.NowMs-(180*24*time.Hour).Milliseconds())
	if err != nil {
		return err
	}
	for _, d := range list {
		if d.Removed {
			m.RemovedKeys = append(m.RemovedKeys, d.Key)
		} else if len(m.Conditions) < work.MaxProjectConditions {
			m.Conditions = append(m.Conditions, d)
		}
	}
	read.Receive(m)
	return nil
}

// ReplyResultTextID accepts only the confirmed visible receipt of a final result of this Work.
func (s *Store) ReplyResultTextID(ctx context.Context, id, message string) (string, error) {
	var raw []byte
	var text string
	err := s.db.QueryRowContext(ctx, `SELECT text_id,receipt FROM assistant_publications
 WHERE work_id=? AND outcome='published' AND json_valid(CAST(receipt AS TEXT)) AND json_extract(CAST(receipt AS TEXT),'$.messageId')=?`, id, message).Scan(&text, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return s.bridgeReplyResult(ctx, id, message)
	}
	if err != nil {
		return "", err
	}
	var receipt workbridgev1.VisibleReceipt
	if json.Unmarshal(raw, &receipt) != nil || receipt.Validate() != nil || receipt.WorkID != id || receipt.MessageID != message || receipt.Kind != workbridgev1.WorkFinal || receipt.TextID != text {
		return "", nil
	}
	return text, nil
}

// FirstResultSeq returns the local sequence of the first ordinary result the representative addressed to the owner.
func (s *Store) FirstResultSeq(ctx context.Context, id string) (int64, error) {
	var seq int64
	err := s.db.QueryRowContext(ctx, `SELECT coalesce(min(e.seq),0) FROM events e
 JOIN items i ON i.work_id=e.work_id AND i.id=e.item_id
 JOIN works w ON w.id=e.work_id
 JOIN results r ON r.work_id=e.work_id AND r.item_id=e.item_id AND r.submitted_by=w.representative_id
 WHERE e.work_id=? AND e.kind=? AND r.service_action='' AND trim(r.text)<>''
 AND ((i.parent_id='' AND i.source_message_id<>'' AND i.kind IN ('task','')) OR (i.kind='inbox' AND r.to_person=1))`, id, work.EventResultSubmitted).Scan(&seq)
	return seq, err
}

// bridgeReplyResult matches the live Messenger reply to the deterministic id of a Bridge
// result in this Work's signed conversation. Local publications always require their receipt.
func (s *Store) bridgeReplyResult(ctx context.Context, id, message string) (string, error) {
	var raw []byte
	var owner string
	err := s.db.QueryRowContext(ctx, `SELECT a.scope,w.owner_id FROM assistant_work a JOIN works w ON w.id=a.work_id WHERE a.work_id=?`, id).Scan(&raw, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var scope workleasev1.WorkScope
	if json.Unmarshal(raw, &scope) != nil || !scope.Valid() || scope.WorkID != id || scope.OwnerID != owner || scope.ConversationID == "" {
		return "", nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT a.id,a.execution_request_id FROM attempts a
 JOIN results r ON r.work_id=a.work_id AND r.attempt_id=a.id
 JOIN works w ON w.id=a.work_id
 WHERE a.work_id=? AND a.outcome=? AND r.submitted_by=w.representative_id
 AND r.service_action='' AND trim(r.text)<>''
 AND NOT EXISTS (SELECT 1 FROM assistant_attempts l WHERE l.execution_id=a.execution_request_id)`, id, work.OutcomeSubmitted)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var attempt, execution string
		if err := rows.Scan(&attempt, &execution); err != nil {
			return "", err
		}
		if attempt != "" && workconvv1.ReplyMessageID(scope.ConversationID, workconvv1.ReplyKey(workconvv1.ReplyResult, attempt)) == message {
			if err := rows.Close(); err != nil {
				return "", err
			}
			grant, found, e := s.BridgeGrantOf(ctx, id, execution)
			if e != nil || !found || grant.Scope.OwnerID != owner || grant.Scope.ConversationID != scope.ConversationID {
				return "", e
			}
			return attempt, nil
		}
	}
	return "", rows.Err()
}

// SetProjectSource remembers only the earlier Work id until Core can confirm the new conversation.
func (s *Store) SetProjectSource(ctx context.Context, id string, attempt int64, source string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE work_creations SET project_source=? WHERE work_id=? AND attempt=? AND state='open'`, source, id, attempt)
	return err
}

// ProjectSource reads the continuation of this creation attempt, never an earlier one.
func (s *Store) ProjectSource(ctx context.Context, id string, attempt int64) (string, error) {
	var source string
	err := s.db.QueryRowContext(ctx, `SELECT project_source FROM work_creations WHERE work_id=? AND attempt=? AND state='open'`, id, attempt).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return source, err
}
