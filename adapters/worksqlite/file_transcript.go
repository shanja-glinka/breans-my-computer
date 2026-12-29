package worksqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/speechv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

var errTranscript = errors.New("the local recording or its lease is unavailable")

// FileTranscript starts a single recognition or finishes the generation held by the caller.
// A competing reader gets only the state. An expired holder cannot replace newer text.
func (s *Store) FileTranscript(ctx context.Context, workID, fileID string, finish *workv1.FileTranscript) (workv1.FileTranscript, error) {
	var out workv1.FileTranscript
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback() }()
	var mime string
	err = tx.QueryRowContext(ctx, "SELECT content_type FROM message_files WHERE work_id=? AND id=? AND state='delivered'", workID, fileID).Scan(&mime)
	if err != nil || !attachment.IsAV(mime) || attachment.IsVideo(mime) {
		return out, errTranscript
	}
	now := s.clock.Now()
	if finish == nil {
		lease := uuid.NewString()
		res, err := tx.ExecContext(ctx, `INSERT INTO file_transcripts (work_id,file_id,state,lease,lease_until)
   VALUES (?,?,'working',?,?)
   ON CONFLICT(work_id,file_id) DO UPDATE SET state='working',lease=excluded.lease,lease_until=excluded.lease_until,reason=''
   WHERE (state='working' AND lease_until<=?) OR (state='failed' AND reason NOT IN ('no_speech','unreadable'))`, workID, fileID, lease, now.Add(6*time.Minute).UnixMilli(), now.UnixMilli())
		if err != nil {
			return out, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return out, err
		} else if n == 1 {
			out.Lease = lease
		}
	} else {
		if finish.Lease == "" || len(finish.Text) > speechv1.MaxVoiceTextBytes || len(finish.Language) > 16 || len(finish.Model) > 128 || finish.ProcessedMs < 0 {
			return out, errTranscript
		}
		state := "done"
		if finish.Reason != "" {
			state = "failed"
		}
		result, err := tx.ExecContext(ctx, `UPDATE file_transcripts SET state=?,text=?,language=?,model=?,processed_ms=?,reason=?,lease='',lease_until=0
   WHERE work_id=? AND file_id=? AND state='working' AND lease=? AND lease_until>?`, state, finish.Text, finish.Language, finish.Model, finish.ProcessedMs, finish.Reason, workID, fileID, finish.Lease, now.UnixMilli())
		if err != nil {
			return out, err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return out, errTranscript
		}
	}
	err = tx.QueryRowContext(ctx, `SELECT state,text,language,model,processed_ms,reason FROM file_transcripts WHERE work_id=? AND file_id=?`, workID, fileID).Scan(&out.State, &out.Text, &out.Language, &out.Model, &out.ProcessedMs, &out.Reason)
	if err != nil {
		return workv1.FileTranscript{}, err
	}
	return out, tx.Commit()
}
