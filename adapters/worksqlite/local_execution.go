package worksqlite

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// ReadLocalReady reads the eligible tasks of one authorized agent in a snapshot.
func (s *Store) ReadLocalReady(ctx context.Context, workID, participantID string, digest [32]byte, after int64, limit int) ([]work.Item, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin local ready read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	grant, err := readAgentPostGrant(ctx, tx, workID, participantID, digest)
	if err != nil {
		return nil, err
	}
	if !grant.ExecuteOwnTasks {
		return nil, workstate.ErrAgentPostUnauthorized
	}
	st, registered, err := loadState(ctx, tx, workID)
	if err != nil {
		return nil, err
	}
	if !registered || !st.Work.LocalOnly {
		return nil, workstate.ErrAgentPostUnauthorized
	}
	return st.LocalReady(grant.ParticipantID, after, limit)
}
