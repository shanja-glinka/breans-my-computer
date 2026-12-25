package worksqlite

import (
	"context"
	"database/sql"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workconvv1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// ReadAssistantGitHubScope returns the state only for the current unfenced turn and exact accepted input set.
func (s *Store) ReadAssistantGitHubScope(ctx context.Context, req workconvv1.ActRequest) (state work.State, found bool, err error) {
	err = s.assistantTransaction(ctx, func(tx *sql.Tx) error {
		attempt, err := readAssistantAttempt(ctx, tx, req.InputSet.ActionKey.ExecutionRequestID)
		if err != nil {
			return err
		}
		if attempt.finalKey != nil || attempt.pending {
			return ErrAssistantScope
		}
		reason, err := assistantFinalAllowed(ctx, tx, req, attempt)
		if err != nil {
			return err
		}
		if reason != "" {
			return ErrAssistantScope
		}
		state, found, err = loadState(ctx, tx, req.Scope.WorkID)
		return err
	})
	if errors.Is(err, ErrAssistantScope) {
		return work.State{}, false, nil
	}
	return state, found, err
}
