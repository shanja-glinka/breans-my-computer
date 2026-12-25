package worksqlite

import (
	"context"
	"database/sql"
	"fmt"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// ReadLocalCoordination checks the grant and reads the selected cooperator's
// visible items from one snapshot.
func (s *Store) ReadLocalCoordination(ctx context.Context, workID, participantID string, digest [32]byte, after int64, limit int) ([]work.LocalCoordinationItem, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin coordination read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	grant, err := readAgentPostGrant(ctx, tx, workID, participantID, digest)
	if err != nil {
		return nil, err
	}
	if !grant.Coordinate {
		return nil, workstate.ErrAgentPostUnauthorized
	}
	state, registered, err := loadState(ctx, tx, workID)
	if err != nil {
		return nil, err
	}
	if !registered || !state.IsLocalCooperator(grant.ParticipantID) {
		return nil, workstate.ErrAgentPostUnauthorized
	}
	return state.LocalCoordination(grant.ParticipantID, after, limit)
}

// ApplyLocalCooperatorRegistration checks immutable revisions before committing the owner command.
func (s *Store) ApplyLocalCooperatorRegistration(ctx context.Context, workID, commandID, fingerprint, revision string, apply workstate.Transition) (workstate.Receipt, work.State, error) {
	hook := &folderHook{guard: unusedLocalRevision(workID, revision)}
	return s.apply(ctx, workID, commandID, fingerprint, apply, hook)
}

func unusedLocalRevision(workID, revision string) workstate.WorkRegistrationGuard {
	return func(ctx context.Context, history workstate.PolicyRevisionHistoryReader, _ bool) error {
		revisions, err := history.WorkConfigRevisions(ctx, workID)
		if err != nil {
			return err
		}
		if slices.Contains(revisions, revision) {
			return fmt.Errorf("%w: local Work revision was already used", work.ErrConflict)
		}
		return nil
	}
}
