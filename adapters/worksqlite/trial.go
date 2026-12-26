package worksqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// readTrial treats a malformed trial as a damaged Work, never as an ordinary registration.
func readTrial(ctx context.Context, q querier, id string) (work.TeamTrial, error) {
	var t work.TeamTrial
	err := q.QueryRowContext(ctx, `SELECT trial_of, trial_draft, trial_source, trial_attempt, accepted_tree
		FROM work_team_trials WHERE work_id = ?`, id).Scan(&t.TrialOf, &t.TrialDraft, &t.TrialSource, &t.TrialAttempt, &t.AcceptedTree)
	if errors.Is(err, sql.ErrNoRows) {
		return work.TeamTrial{}, nil
	}
	if err != nil {
		return work.TeamTrial{}, fmt.Errorf("read team trial: %w", err)
	}
	f := workbridgev1.ProjectFolder{TrialOf: t.TrialOf, TrialDraft: t.TrialDraft, TrialSource: t.TrialSource, TrialAttempt: t.TrialAttempt}
	if f.TrialOf == "" || f.TrialOf == id || !f.Valid() {
		return work.TeamTrial{}, errors.New("invalid stored team trial")
	}
	return t, nil
}

// syncTrial stores the origin once, in the same transaction as the first registration.
func syncTrial(ctx context.Context, tx *sql.Tx, id string, registered bool, prev, next work.TeamTrial) error {
	if prev == next {
		return nil
	}
	if !registered {
		_, err := tx.ExecContext(ctx, `INSERT INTO work_team_trials
			(work_id, trial_of, trial_draft, trial_source, trial_attempt, accepted_tree) VALUES (?, ?, ?, ?, ?, ?)`,
			id, next.TrialOf, next.TrialDraft, next.TrialSource, next.TrialAttempt, next.AcceptedTree)
		return err
	}
	prev.AcceptedTree = next.AcceptedTree
	if !next.Active() || prev != next {
		return errors.New("a Work cannot switch team trials")
	}
	_, err := tx.ExecContext(ctx, "UPDATE work_team_trials SET accepted_tree = ? WHERE work_id = ?", next.AcceptedTree, id)
	return err
}
