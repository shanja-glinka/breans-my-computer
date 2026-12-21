// Package taskexecution consumes accepted instrumental tasks and durable effects.
package taskexecution

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	task "github.com/shanja-glinka/agent-threads/services/main/internal/domain/instrumental"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/instrumental"
	orchports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// Execute restores actual task files, runs one isolated approved tool and submits
// its revision to the domain owner. It never treats process exit as acceptance.
//
// Settle handles the stopped tool's proposals that must finish before the task
// stop is recorded: the recorded stop makes domain acceptance available, so all
// proposed effects are performed or left unknown first. AfterStop handles
// proposals that require the recorded stop, such as a child wait.
//
// Model performs the task's single admitted model call after the current
// model permission check and before the tool starts; the reply becomes the
// tool's input. A model-dispatching task without Model is refused unsent.
type Execute struct {
	Store     ports.Repository
	Authority ports.Authority
	Workspace ports.Workspace
	Executor  ports.Executor
	Acceptor  ports.Acceptor
	Journal   ports.RuntimeJournal
	Stops     ports.StopRecorder
	Settle    func(context.Context, task.Task, ports.Proof, ports.Result) error
	AfterStop func(context.Context, task.Task, ports.Proof, ports.Result, task.Snapshot, task.StopProof) error
	Model     func(context.Context, task.Task) (json.RawMessage, error)
}

// Input binds a protected execution to a task scope and current Orch attempt.
type Input struct {
	TaskID, OwnerID, ProjectID string
	Proof                      ports.Proof
	Request                    ports.Request
	ModelDispatch              bool
}

// Handle rechecks authority before files, process, model dispatch, capture and
// semantic acceptance. Any uncertain process termination prevents file capture.
func (x Execute) Handle(ctx context.Context, in Input) (snapshot task.Snapshot, err error) {
	started := false
	defer func() {
		if err != nil && !started {
			err = errors.Join(task.ErrNotStarted, err)
		}
	}()
	if x.Journal == nil || x.Stops == nil || x.Acceptor == nil {
		return task.Snapshot{}, task.ErrUnsupported
	}
	accepted, err := x.Store.LoadTask(ctx, in.TaskID, in.OwnerID, in.ProjectID)
	if err != nil {
		return task.Snapshot{}, err
	}
	if err := accepted.Validate(); err != nil {
		return task.Snapshot{}, err
	}
	if !slices.Contains(accepted.Scope.Tools, in.Request.Tool) || !json.Valid(in.Request.Input) || int64(len(in.Request.Input)) > accepted.Bounds.MaxOutputBytes {
		return task.Snapshot{}, task.ErrDenied
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(accepted.Bounds.TimeoutMS)*time.Millisecond)
	defer cancel()
	if err := x.Authority.Check(ctx, accepted, task.ActionWorkspace); err != nil {
		return task.Snapshot{}, err
	}
	lease, err := x.Workspace.Restore(ctx, accepted)
	if err != nil {
		return task.Snapshot{}, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			err = errors.Join(err, lease.Close())
		}
	}()
	if err := x.Authority.Check(ctx, accepted, task.ActionProcess); err != nil {
		return task.Snapshot{}, err
	}
	if len(accepted.Scope.Destinations) > 0 {
		if err := x.Authority.Check(ctx, accepted, task.ActionNetwork); err != nil {
			return task.Snapshot{}, err
		}
	}
	if in.ModelDispatch {
		if x.Model == nil {
			return task.Snapshot{}, task.ErrUnsupported
		}
		if err := x.Authority.Check(ctx, accepted, task.ActionModel); err != nil {
			return task.Snapshot{}, err
		}
	}
	started = true
	request, modelSent := in.Request, false
	if in.ModelDispatch {
		reply, err := x.Model(ctx, accepted)
		if errors.Is(err, orchports.ErrNotStarted) {
			started = false
			return task.Snapshot{}, err
		}
		if err != nil {
			return task.Snapshot{}, errors.Join(err, task.ErrUnknown)
		}
		modelSent = true
		request.Input, err = json.Marshal(struct {
			Input json.RawMessage `json:"input"`
			Model json.RawMessage `json:"model"`
		}{in.Request.Input, reply})
		if err != nil || int64(len(request.Input)) > accepted.Bounds.MaxOutputBytes {
			return task.Snapshot{}, errors.Join(task.ErrDenied, task.ErrUnknown, err)
		}
	}
	result, err := x.Executor.Execute(ctx, accepted, lease, request)
	if err != nil || !result.Stopped {
		if errors.Is(err, task.ErrUnsupported) {
			// No process started; a model call already sent keeps the
			// attempt a possible send.
			if !modelSent {
				started = false
				return task.Snapshot{}, err
			}
			return task.Snapshot{}, errors.Join(err, task.ErrUnknown)
		}
		cleanup = result.Stopped
		return task.Snapshot{}, errors.Join(err, task.ErrUnknown)
	}
	if !json.Valid(result.Output) || int64(len(result.Output)) > accepted.Bounds.MaxOutputBytes {
		return task.Snapshot{}, task.ErrInvalid
	}
	if err := x.Authority.Check(ctx, accepted, task.ActionWorkspace); err != nil {
		return task.Snapshot{}, err
	}
	snapshot, err = lease.Capture(ctx)
	if err != nil {
		return task.Snapshot{}, err
	}
	if err := x.Store.SaveWorkspace(ctx, in.Proof, accepted, snapshot); err != nil {
		return task.Snapshot{}, err
	}
	{
		stop, stopErr := x.Journal.RecordStop(ctx, in.Proof, accepted, snapshot, result)
		if stopErr != nil {
			return snapshot, stopErr
		}
		if x.Settle != nil {
			if err := x.Settle(ctx, accepted, in.Proof, result); err != nil {
				return snapshot, err
			}
		}
		if err := x.Stops.RecordTaskStop(ctx, in.Proof, accepted, stop); err != nil {
			return snapshot, err
		}
		if x.AfterStop != nil {
			if err := x.AfterStop(ctx, accepted, in.Proof, result, snapshot, stop); err != nil {
				return snapshot, err
			}
		}
	}
	if err := x.Authority.Check(ctx, accepted, task.ActionAccept); err != nil {
		return snapshot, err
	}
	err = x.Acceptor.Accept(ctx, accepted, snapshot, result)
	return snapshot, err
}

// ApplyEffect performs a task-scoped mutation only after its sent state has
// committed durably. A replay after lost acknowledgement remains blocked.
type ApplyEffect struct {
	Store     ports.Repository
	Authority ports.Authority
	Executor  ports.EffectExecutor
}

// Handle persists proposal, authorization and sent before the external call.
// Errors after sent leave unknown, including failure to persist the receipt.
// The executor receives the journaled sent effect, including any receipt from
// an earlier no-effect reconciliation that identifies this send.
func (x ApplyEffect) Handle(ctx context.Context, accepted task.Task, proof ports.Proof, proposal task.Effect) (task.Effect, error) {
	if err := accepted.Validate(); err != nil {
		return task.Effect{}, err
	}
	if err := proposal.Validate(accepted); err != nil {
		return task.Effect{}, err
	}
	if err := x.Authority.Check(ctx, accepted, task.ActionEffect); err != nil {
		return task.Effect{}, err
	}
	stored, err := x.Store.ProposeEffect(ctx, proof, accepted, proposal)
	if err != nil {
		return task.Effect{}, err
	}
	if !stored.SameIntent(proposal) {
		return task.Effect{}, task.ErrConflict
	}
	if stored.State == task.EffectCompleted {
		return stored, nil
	}
	if stored.State == task.EffectSent || stored.State == task.EffectUnknown {
		return stored, task.ErrUnknown
	}
	if stored.State == task.EffectProposed {
		stored, err = x.Store.TransitionEffect(ctx, proof, accepted, stored, task.EffectAuthorized, nil, false)
		if err != nil {
			return stored, err
		}
	}
	if err := x.Authority.Check(ctx, accepted, task.ActionEffect); err != nil {
		return stored, err
	}
	if stored.Destination != "" && !slices.Contains(accepted.Scope.EffectDestinations, stored.Destination) {
		if err := x.Authority.Check(ctx, accepted, task.ActionNetwork); err != nil {
			return stored, err
		}
	}
	stored, err = x.Store.TransitionEffect(ctx, proof, accepted, stored, task.EffectSent, nil, false)
	if err != nil {
		return stored, err
	}
	receipt, performErr := x.Executor.Perform(ctx, accepted, stored)
	if performErr != nil {
		unknown, recordErr := x.Store.TransitionEffect(ctx, proof, accepted, stored, task.EffectUnknown, nil, false)
		return unknown, errors.Join(task.ErrUnknown, performErr, recordErr)
	}
	if !json.Valid(receipt) || int64(len(receipt)) > accepted.Bounds.MaxOutputBytes {
		return stored, task.ErrUnknown
	}
	completed, err := x.Store.TransitionEffect(ctx, proof, accepted, stored, task.EffectCompleted, receipt, false)
	if err != nil {
		return stored, errors.Join(task.ErrUnknown, err)
	}
	return completed, nil
}

// ReconcileEffect asks the effect owner for independent evidence; no-effect
// proof permits the same precondition-bound operation to be authorized again.
// The owner must fence any send still in flight before reporting no effect;
// the journal keeps that evidence as the receipt of the reauthorized send.
type ReconcileEffect struct {
	Store     ports.Repository
	Authority ports.Authority
	Executor  ports.EffectExecutor
}

// Handle never uses an operator assertion or exit code as no-effect evidence.
func (x ReconcileEffect) Handle(ctx context.Context, accepted task.Task, proof ports.Proof, effect task.Effect) (task.Effect, error) {
	if err := effect.Validate(accepted); err != nil {
		return task.Effect{}, err
	}
	if effect.State != task.EffectSent && effect.State != task.EffectUnknown {
		return task.Effect{}, task.ErrConflict
	}
	if err := x.Authority.Check(ctx, accepted, task.ActionEffect); err != nil {
		return task.Effect{}, err
	}
	receipt, completed, noEffect, err := x.Executor.Reconcile(ctx, accepted, effect)
	if err != nil || completed == noEffect || !json.Valid(receipt) || int64(len(receipt)) > accepted.Bounds.MaxOutputBytes {
		return effect, errors.Join(task.ErrUnknown, err)
	}
	next := task.EffectCompleted
	if noEffect {
		next = task.EffectAuthorized
	}
	return x.Store.TransitionEffect(ctx, proof, accepted, effect, next, receipt, true)
}
