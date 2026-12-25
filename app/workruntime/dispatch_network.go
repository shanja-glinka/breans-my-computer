package workruntime

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// dispatchNetwork fences each execution request across reconciliation and delivery. The long slot also admits the
// outbox's cancellation, which uses the bridge timeout and keeps its normal delivery receipt and acknowledgement.
type dispatchNetwork struct {
	mu     sync.Mutex
	active map[string]bool
	long   bool
}

type reconcileCallKey struct{}

type reconcileCall struct {
	ref      AttemptRef
	safety   bool
	assigned time.Time
	current  func() bool
}

// ReconcileCall identifies the run, class and assignment time of a dispatcher's executor call.
func ReconcileCall(ctx context.Context) (ref AttemptRef, safety bool, assigned time.Time) {
	call, _ := ctx.Value(reconcileCallKey{}).(reconcileCall)
	return call.ref, call.safety, call.assigned
}

// ReconcileCallIsCurrent reports whether the call may still save a run binding.
func ReconcileCallIsCurrent(ctx context.Context) bool {
	call, _ := ctx.Value(reconcileCallKey{}).(reconcileCall)
	return call.current == nil || call.current()
}

func (n *dispatchNetwork) take(id string, long bool) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.active[id] || (long && n.long) {
		return false
	}
	if n.active == nil {
		n.active = make(map[string]bool)
	}
	n.active[id] = true
	if long {
		n.long = true
	}
	return true
}

func (n *dispatchNetwork) release(id string, long bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.active, id)
	if long {
		n.long = false
	}
}

// DeliveryExecutor shares the dispatcher's cancellation admission with the normal outbox delivery path.
func (d *Dispatch) DeliveryExecutor() workstate.Executor {
	return dispatchDeliveryExecutor{Executor: d.uc.executor, network: &d.network}
}

type dispatchDeliveryExecutor struct {
	workstate.Executor
	network *dispatchNetwork
}

// Start preserves the execution fence while submission can write its RunID.
func (e dispatchDeliveryExecutor) Start(ctx context.Context, req work.Outgoing) (workstate.ExecutionReport, error) {
	if !e.network.take(req.ExecutionRequestID, false) {
		return workstate.ExecutionReport{}, errors.New("execution submission waits for reconciliation")
	}
	defer e.network.release(req.ExecutionRequestID, false)
	return e.Executor.Start(ctx, req)
}

// Cancel defers an outbox retry while the execution request or the shared long slot is in use.
func (e dispatchDeliveryExecutor) Cancel(ctx context.Context, id string) (workstate.ExecutionReport, error) {
	if !e.network.take(id, true) {
		return workstate.ExecutionReport{}, errors.New("execution cancellation waits for reconciliation")
	}
	defer e.network.release(id, true)
	return e.Executor.Cancel(ctx, id)
}
