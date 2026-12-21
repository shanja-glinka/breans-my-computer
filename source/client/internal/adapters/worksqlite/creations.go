package worksqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
)

var (
	_ ports.CreationMemoReader   = (*Store)(nil)
	_ ports.CreationMemoWriter   = (*Store)(nil)
	_ ports.WorkCreationAttempts = (*Store)(nil)
)

// CreationMemo returns the memo of the last creation attempt of the work and whether one exists. The memo is the only
// trace of an attempt: the local work is never deleted, so an abandoned attempt leaves the work and this marker.
func (s *Store) CreationMemo(ctx context.Context, workID string) (ports.CreationMemo, bool, error) {
	var (
		memo   ports.CreationMemo
		direct int
	)
	err := s.db.QueryRowContext(ctx, selectCreationSQL, workID).Scan(&memo.Attempt, &memo.Revision, &memo.State, &direct)
	if errors.Is(err, sql.ErrNoRows) {
		return ports.CreationMemo{}, false, nil
	}
	if err != nil {
		return ports.CreationMemo{}, false, fmt.Errorf("read creation memo of work %q: %w", workID, err)
	}
	memo.Direct = direct == 1
	return memo, true, nil
}

// BeginCreation records the attempt as open. An older attempt of the memo is replaced, whatever its state; the same
// or a newer attempt is kept as it is. It reports whether the attempt is now the memo.
func (s *Store) BeginCreation(ctx context.Context, workID string, attempt int64, revision string, direct bool) (bool, error) {
	if workID == "" || revision == "" || attempt <= 0 {
		return false, errors.New("worksqlite: a creation memo needs a work, an attempt and a revision")
	}
	flag := 0
	if direct {
		flag = 1
	}
	res, err := s.db.ExecContext(ctx, beginCreationSQL, workID, attempt, revision, flag)
	if err != nil {
		return false, fmt.Errorf("begin creation of work %q: %w", workID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("begin creation of work %q: %w", workID, err)
	}
	return n == 1, nil
}

// AbandonCreation marks the attempt abandoned when it is the open attempt of the memo. The work stays in the store.
func (s *Store) AbandonCreation(ctx context.Context, workID string, attempt int64) error {
	return s.closeCreation(ctx, workID, attempt, ports.CreationAbandoned)
}

// RegisteredCreation marks the attempt registered after Core confirms it, including after a rebind. The push of the work waits for this
// mark, so it is woken at once: the memo is not a journal commit, and no other wake would come.
func (s *Store) RegisteredCreation(ctx context.Context, workID string, attempt int64) error {
	res, err := s.db.ExecContext(ctx, registerCreationSQL, workID, attempt)
	if err != nil {
		return fmt.Errorf("mark creation of work %q registered: %w", workID, err)
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("read registration change of work %q: %w", workID, err)
	}
	if changed > 0 {
		s.WakePushes()
	}
	return nil
}

// closeCreation moves the open attempt to state; any other attempt or state is left as it is.
func (s *Store) closeCreation(ctx context.Context, workID string, attempt int64, state string) error {
	if _, err := s.db.ExecContext(ctx, closeCreationSQL, state, workID, attempt); err != nil {
		return fmt.Errorf("mark creation of work %q %s: %w", workID, state, err)
	}
	return nil
}

// CreationAttempt returns the open creation attempt of the work, which its registration carries, and whether there is
// one. A work with no memo, a registered one and an abandoned one have none.
func (s *Store) CreationAttempt(ctx context.Context, workID string) (attempt int64, open bool, err error) {
	err = s.db.QueryRowContext(ctx, openCreationSQL, workID).Scan(&attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read creation attempt of work %q: %w", workID, err)
	}
	return attempt, true, nil
}
