package worksqlite

import (
	"context"
	"database/sql"
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// ReadAssistantSet returns the input set journaled for one started attempt: its work, execution and native turn, the revision and the
// ordered inputs, with the set digest. The action call id is not part of it and is left empty for the caller to name. found is false
// for an execution id the journal does not hold, so the caller refuses the action before any write.
func (s *Store) ReadAssistantSet(ctx context.Context, id string) (set workleasev1.InputSetReceipt, found bool, err error) {
	err = s.assistantTransaction(ctx, func(tx *sql.Tx) error {
		a, err := readAssistantAttempt(ctx, tx, id)
		if errors.Is(err, ErrAssistantScope) {
			return nil
		}
		if err != nil {
			return err
		}
		set = workleasev1.InputSetReceipt{
			ActionKey:        workleasev1.ActionKey{WorkID: a.start.Scope.WorkID, ExecutionRequestID: id, NativeTurnID: a.nativeID},
			InputSetRevision: a.revision, Inputs: a.inputs,
		}
		set.Digest, err = set.SetDigest()
		found = err == nil
		return err
	})
	if err != nil {
		return workleasev1.InputSetReceipt{}, false, err
	}
	return set, found, nil
}
