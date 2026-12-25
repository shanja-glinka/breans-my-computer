package workruntime

import (
	"context"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// reasonLostRequest is the reason recorded when the executor does not know a request that the
// outbox had acknowledged. The request was accepted and then lost, so it is recorded as an unknown
// effect for a person to reconcile, and it is never restarted by the runtime.
const reasonLostRequest = "executor does not know an acknowledged request; a person reconciles it"

// RecoverResult counts what Recover did for the works it was given. Failed lists the requests
// that the last delivery pass left unacknowledged. Retry lists the calls to the executor that failed
// while the accepted attempts were asked for their status or cancelled; they are not lost and the next
// pass asks again. Only a failure of the local store ends Recover with an error.
type RecoverResult struct {
	Delivered int
	Checked   int
	Cancelled int
	Failed    []DeliveryFailure
	Retry     []DeliveryFailure
}

// Recover brings the works back in line with the executor after a start. It runs delivery passes
// while a pass acknowledges something, so a request freed by an earlier pass is delivered, and it
// stops on the pass that acknowledges nothing. Then, for every work, it asks the executor about every
// open attempt that the executor has accepted, which is every open attempt whose execute request is
// acknowledged: a stopping item is cancelled again, and any other attempt has its status asked. This holds for
// a work that also holds an unacknowledged request, because an accepted attempt runs whatever its work holds. An
// acknowledged request that the executor does not know is recorded as an unknown effect with reasonLostRequest,
// so it is reconciled and never restarted blindly. An executor call that fails is kept in Retry and asked again on
// a later pass. A cancel answer for another execution request is a failed call of the same kind. An outbox or store
// failure ends the recovery with its error, because the open attempts cannot then be told acknowledged from unsent.
type Recover struct {
	store    workstate.Store
	executor workstate.Executor
	deliver  *Deliver
	results  *RecordResult
}

// NewRecover wires the scenario to the store, the executor, the delivery and the result recorder.
func NewRecover(store workstate.Store, executor workstate.Executor, deliver *Deliver, results *RecordResult) *Recover {
	return &Recover{store: store, executor: executor, deliver: deliver, results: results}
}

// Execute recovers the works in workIDs and returns the counts. A failure of one work does not
// stop the others; their local errors are joined. A failed executor call is not an error: it is in
// RecoverResult.Retry.
func (uc *Recover) Execute(ctx context.Context, workIDs []string) (RecoverResult, error) {
	var res RecoverResult
	for {
		pass, err := uc.deliver.Execute(ctx)
		res.Delivered += pass.Acked
		res.Failed = pass.Failed
		if err != nil {
			return res, fmt.Errorf("recover: deliver outbox: %w", err)
		}
		if pass.Acked == 0 {
			break
		}
	}
	pending, err := pendingExecutions(ctx, uc.deliver.outbox)
	if err != nil {
		return res, fmt.Errorf("recover: %w", err)
	}
	var tally reconcileTally
	var errs []error
	for _, workID := range workIDs {
		st, err := uc.store.Load(ctx, workID)
		if err != nil {
			errs = append(errs, fmt.Errorf("recover work %q: %w", workID, err))
			continue
		}
		if err := checkAccepted(ctx, uc.executor, uc.results, workID, st, pending, &tally); err != nil {
			errs = append(errs, fmt.Errorf("recover work %q: %w", workID, err))
		}
	}
	res.Checked, res.Cancelled, res.Retry = tally.checked, tally.cancelled, tally.retry
	return res, errors.Join(errs...)
}
