package taskexecution

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	task "github.com/shanja-glinka/agent-threads/services/main/internal/domain/instrumental"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	taskports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/instrumental"
	orchports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// HostConfig composes the task consumer inside the existing Host Worker.
// Repository returns a client bound to one attempt, so mutable request context
// is never shared between concurrent tasks. RuntimeReady must prove the actual
// isolation implementation before advertising the task feature.
type HostConfig struct {
	HostID       string
	Repository   func(taskports.Proof, string, string, string) taskports.Repository
	Authority    taskports.Authority
	Workspace    taskports.Workspace
	Executor     taskports.Executor
	Journal      taskports.RuntimeJournal
	RuntimeReady func(context.Context, string) bool
}

// HostExecutor restores real workspaces under the existing host attempt lifecycle.
// It never uses the ordinary CLI credential HOME as a task filesystem.
type HostExecutor struct{ config HostConfig }

var _ orchports.InstrumentalTaskExecutor = (*HostExecutor)(nil)

// NewHostExecutor refuses an incomplete consumer rather than advertising a shell.
func NewHostExecutor(config HostConfig) (*HostExecutor, error) {
	if config.HostID == "" || config.Repository == nil || config.Workspace == nil || config.Executor == nil || config.Journal == nil || config.RuntimeReady == nil {
		return nil, task.ErrUnsupported
	}
	return &HostExecutor{config: config}, nil
}

// RuntimeSupported invokes the deployment's real non-inference isolation probe.
func (x *HostExecutor) RuntimeSupported(ctx context.Context, executor string) bool {
	return x.config.RuntimeReady(ctx, executor)
}

type pendingAcceptor struct{}

// toolResult decodes the bounded proposal protocol of a stopped tool.
func toolResult(result taskports.Result) (taskports.ToolResult, error) {
	var proposals taskports.ToolResult
	if json.Unmarshal(result.Output, &proposals) != nil {
		return proposals, task.ErrInvalid
	}
	if len(proposals.Effects) > 64 {
		return proposals, task.ErrDenied
	}
	return proposals, nil
}

func (pendingAcceptor) Accept(context.Context, task.Task, task.Snapshot, taskports.Result) error {
	return task.ErrAwaitingAcceptance
}

// ExecuteInstrumental uses only the immutable accepted task's tool request,
// validates the exact selected owner connection and returns a pending revision.
// An ordinary Orch result receipt still does not complete the task domain.
// A model-dispatching task is refused unsent: it needs [ExecuteInstrumentalModel].
func (x *HostExecutor) ExecuteInstrumental(ctx context.Context, env orchports.Envelope) (orchports.TurnResult, error) {
	return x.ExecuteInstrumentalModel(ctx, env, nil)
}

// ExecuteInstrumentalModel is ExecuteInstrumental with the host's provider
// call for a model-dispatching task. The attempt's own permit and dispatch
// check cover exactly one call, made only on a verified route (PC-Q06); its
// measured usage is returned with every outcome so both ledgers settle it.
func (x *HostExecutor) ExecuteInstrumentalModel(ctx context.Context, env orchports.Envelope, call ModelCall) (orchports.TurnResult, error) {
	if env.Authority == nil || env.Authority.Origin != "task" || env.SelectedRoute == nil {
		return orchports.TurnResult{}, task.ErrNotStarted
	}
	auth := env.Authority
	proof := taskports.Proof{JobID: env.JobID, AttemptID: env.AttemptID, HostID: x.config.HostID, Fence: env.Fence}
	store := x.config.Repository(proof, auth.IntentID, auth.RequesterID, auth.ContainerID)
	stops, ok := store.(taskports.StopRecorder)
	if !ok {
		return orchports.TurnResult{}, errors.Join(task.ErrNotStarted, task.ErrUnsupported)
	}
	accepted, err := store.LoadTask(ctx, auth.IntentID, auth.RequesterID, auth.ContainerID)
	if err != nil {
		return orchports.TurnResult{}, errors.Join(task.ErrNotStarted, err)
	}
	if accepted.Run.ModelDispatch && (call == nil || !modelRouteVerified(*env.SelectedRoute)) {
		return orchports.TurnResult{}, errors.Join(task.ErrNotStarted, ErrModelUnverified)
	}
	if !bytes.Equal([]byte("sha256:"+accepted.DefinitionDigest()), env.SpecDigest) || accepted.ConnectionID != env.SelectedRoute.ConnectionID || env.SelectedRoute.CredentialOwnerID != accepted.Scope.OwnerID || accepted.Scope.OwnerID != auth.BudgetOwnerID || accepted.RootID != auth.RootOperationID || accepted.Run.Tool == "" || !json.Valid(accepted.Run.Input) {
		return orchports.TurnResult{}, errors.Join(task.ErrNotStarted, task.ErrDenied)
	}
	authority := x.config.Authority
	if authority == nil {
		authority, _ = store.(taskports.Authority)
	}
	if authority == nil {
		return orchports.TurnResult{}, errors.Join(task.ErrNotStarted, task.ErrUnsupported)
	}
	input := accepted.Run.Input
	if reader, ok := store.(taskports.ChildReader); ok {
		children, err := reader.ReadChildren(ctx, proof, accepted)
		if err != nil {
			return orchports.TurnResult{}, errors.Join(task.ErrNotStarted, err)
		}
		if len(children) > 0 {
			input, err = json.Marshal(struct {
				Input    json.RawMessage `json:"input"`
				Children []task.Task     `json:"children"`
			}{accepted.Run.Input, children})
			if err != nil || int64(len(input)) > accepted.Bounds.MaxOutputBytes {
				return orchports.TurnResult{}, errors.Join(task.ErrNotStarted, task.ErrDenied, err)
			}
		}
	}
	var waitingStop task.StopProof
	var usage *orch.Usage
	var model func(context.Context, task.Task) (json.RawMessage, error)
	if accepted.Run.ModelDispatch {
		model = func(ctx context.Context, t task.Task) (json.RawMessage, error) {
			out, err := call(ctx, modelPrompt(t))
			usage = out.Usage
			if err != nil {
				return nil, err
			}
			return modelReply(out), nil
		}
	}
	settle := func(ctx context.Context, t task.Task, _ taskports.Proof, result taskports.Result) error {
		proposals, err := toolResult(result)
		if err != nil {
			return err
		}
		consumer, ok := store.(taskports.EffectConsumer)
		if len(proposals.Effects) > 0 && !ok {
			return task.ErrUnsupported
		}
		for _, proposal := range proposals.Effects {
			proposal.Effect.Args = json.RawMessage(proposal.Args)
			if _, err := consumer.PerformEffect(ctx, t, proposal.Effect, false); err != nil {
				return err
			}
		}
		return nil
	}
	usecase := Execute{Store: store, Authority: authority, Workspace: x.config.Workspace, Executor: x.config.Executor, Acceptor: pendingAcceptor{}, Journal: x.config.Journal, Stops: stops, Settle: settle, AfterStop: func(ctx context.Context, t task.Task, proof taskports.Proof, result taskports.Result, _ task.Snapshot, stop task.StopProof) error {
		proposals, err := toolResult(result)
		if err != nil {
			return err
		}
		if len(proposals.Children) > 0 {
			children, ok := store.(taskports.ChildConsumer)
			if !ok {
				return task.ErrUnsupported
			}
			if err := children.Children(ctx, proof, t, stop, proposals.Children); err != nil {
				return err
			}
			waitingStop = stop
			return task.ErrWaitingChildren
		}
		return nil
	}, Model: model}
	snapshot, err := usecase.Handle(ctx, Input{TaskID: accepted.ID, OwnerID: accepted.Scope.OwnerID, ProjectID: accepted.Scope.ProjectID, Proof: proof, Request: taskports.Request{Tool: accepted.Run.Tool, Input: input}, ModelDispatch: accepted.Run.ModelDispatch})
	if errors.Is(err, task.ErrWaitingChildren) {
		raw, marshalErr := json.Marshal(waitingStop)
		return orchports.TurnResult{Output: raw, Continuation: "waiting_children", Usage: usage}, marshalErr
	}
	if err != nil && !errors.Is(err, task.ErrAwaitingAcceptance) {
		return orchports.TurnResult{Usage: usage}, err
	}
	output, err := json.Marshal(struct {
		TaskID, State, WorkspaceDigest string
		Files                          int
	}{accepted.ID, "result_pending", snapshot.Digest, len(snapshot.Files)})
	return orchports.TurnResult{Output: output, Continuation: "workspace_restored", Usage: usage}, err
}
