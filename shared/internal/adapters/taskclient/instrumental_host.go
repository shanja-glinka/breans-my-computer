package taskclient

import (
	"context"
	"encoding/json"
	"errors"

	task "github.com/shanja-glinka/agent-threads/services/main/internal/domain/instrumental"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/instrumental"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/taskv1"
)

// Poster is the signed machine transport (platform/machinehttp.Client).
type Poster interface {
	Post(ctx context.Context, path, route string, in, out any) error
}

func authorization(accepted task.Task, action task.Action, p taskv1.Proof) taskv1.AuthorizationRequest {
	return taskv1.AuthorizationRequest{Version: 1, TaskID: accepted.ID, TaskVersion: accepted.Version, OwnerID: accepted.Scope.OwnerID, ProjectID: accepted.Scope.ProjectID, ConnectionID: accepted.ConnectionID, CLIGrantID: accepted.CLIGrantID, Action: string(action), DefinitionDigest: accepted.DefinitionDigest(), Proof: p}
}

// Instrumental is an immutable per-attempt client using the enrolled host signer.
// The host receives no Core service key and no global provider credential.
type Instrumental struct {
	http    Poster
	request taskv1.Request
}

// NewInstrumental scopes all mutations to the exact current lease and owner.
func NewInstrumental(http Poster, p ports.Proof, id, owner, project string) *Instrumental {
	return &Instrumental{http: http, request: taskv1.Request{Version: 1, TaskID: id, OwnerID: owner, ProjectID: project, Proof: taskv1.Proof{JobID: p.JobID, AttemptID: p.AttemptID, HostID: p.HostID, Fence: p.Fence}}}
}

var (
	_ ports.Repository   = (*Instrumental)(nil)
	_ ports.Authority    = (*Instrumental)(nil)
	_ ports.StopRecorder = (*Instrumental)(nil)
)

func (c *Instrumental) bound(accepted task.Task, p ports.Proof) bool {
	return accepted.ID == c.request.TaskID && accepted.Scope.OwnerID == c.request.OwnerID && accepted.Scope.ProjectID == c.request.ProjectID && p.JobID == c.request.Proof.JobID && p.AttemptID == c.request.Proof.AttemptID && p.HostID == c.request.Proof.HostID && p.Fence == c.request.Proof.Fence
}

// Check rechecks current Core authority through the lease-bound Orchestrator proxy.
func (c *Instrumental) Check(ctx context.Context, accepted task.Task, action task.Action) error {
	if accepted.ID != c.request.TaskID || accepted.Scope.OwnerID != c.request.OwnerID || accepted.Scope.ProjectID != c.request.ProjectID {
		return task.ErrDenied
	}
	var out taskv1.AuthorizationResponse
	err := c.http.Post(ctx, taskv1.AuthorizePath, taskv1.RouteClass, authorization(accepted, action, c.request.Proof), &out)
	if err != nil {
		return err
	}
	if !out.Allowed {
		return task.ErrDenied
	}
	return nil
}

// LoadTask returns file bytes only after the server checks the current lease and grant.
func (c *Instrumental) LoadTask(ctx context.Context, id, owner, project string) (task.Task, error) {
	if id != c.request.TaskID || owner != c.request.OwnerID || project != c.request.ProjectID {
		return task.Task{}, task.ErrDenied
	}
	return read(ctx, c.http, taskv1.ReadPath+"-host", c.request)
}

func read(ctx context.Context, http Poster, path string, in taskv1.Request) (task.Task, error) {
	var out taskv1.TaskResponse
	if err := http.Post(ctx, path, taskv1.RouteClass, in, &out); err != nil {
		return task.Task{}, err
	}
	var accepted task.Task
	if err := json.Unmarshal(out.Task, &accepted); err != nil {
		return task.Task{}, err
	}
	if accepted.ID != in.TaskID || accepted.Scope.OwnerID != in.OwnerID || accepted.Scope.ProjectID != in.ProjectID {
		return task.Task{}, task.ErrIntegrity
	}
	return accepted, accepted.Validate()
}

// SaveWorkspace commits the exact prior digest and actual validated bytes.
func (c *Instrumental) SaveWorkspace(ctx context.Context, p ports.Proof, accepted task.Task, snapshot task.Snapshot) error {
	if !c.bound(accepted, p) {
		return task.ErrDenied
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	return c.http.Post(ctx, taskv1.WorkspacePath, taskv1.RouteClass, taskv1.WorkspaceRequest{Request: c.request, Snapshot: raw, PreviousDigest: accepted.Workspace.Digest}, &taskv1.Ack{})
}

// RecordTaskStop persists the durable physical runtime checkpoint before any child wait.
func (c *Instrumental) RecordTaskStop(ctx context.Context, p ports.Proof, accepted task.Task, stop task.StopProof) error {
	if !c.bound(accepted, p) {
		return task.ErrDenied
	}
	raw, err := json.Marshal(stop)
	if err != nil {
		return err
	}
	return c.http.Post(ctx, taskv1.StopPath, taskv1.RouteClass, taskv1.StopRequest{Request: c.request, StopProof: raw}, &taskv1.Ack{})
}

// ProposeEffect commits an exact operation intent before authorization.
func (c *Instrumental) ProposeEffect(ctx context.Context, p ports.Proof, accepted task.Task, effect task.Effect) (task.Effect, error) {
	return c.effect(ctx, p, accepted, effect, "", nil, false)
}

// TransitionEffect advances one durable state under the current lease.
func (c *Instrumental) TransitionEffect(ctx context.Context, p ports.Proof, accepted task.Task, effect task.Effect, next task.EffectState, receipt json.RawMessage, reconciled bool) (task.Effect, error) {
	return c.effect(ctx, p, accepted, effect, next, receipt, reconciled)
}

func (c *Instrumental) effect(ctx context.Context, p ports.Proof, accepted task.Task, effect task.Effect, next task.EffectState, receipt json.RawMessage, reconciled bool) (task.Effect, error) {
	if !c.bound(accepted, p) {
		return task.Effect{}, task.ErrDenied
	}
	args := []byte(effect.Args)
	effect.Args = nil
	raw, err := json.Marshal(effect)
	if err != nil {
		return task.Effect{}, err
	}
	var out taskv1.EffectResponse
	err = c.http.Post(ctx, taskv1.EffectPath, taskv1.RouteClass, taskv1.EffectRequest{Request: c.request, Effect: raw, Args: args, NextState: string(next), Receipt: receipt, Reconciled: reconciled}, &out)
	if err != nil {
		return task.Effect{}, err
	}
	if json.Unmarshal(out.Effect, &effect) != nil {
		return task.Effect{}, errors.Join(task.ErrIntegrity, err)
	}
	effect.Args = json.RawMessage(out.Args)
	return effect, nil
}

// Children commits a durable stop-bound wait through the same existing scheduler.
func (c *Instrumental) Children(ctx context.Context, p ports.Proof, parent task.Task, stop task.StopProof, children []ports.Child) error {
	if !c.bound(parent, p) {
		return task.ErrDenied
	}
	raw, err := json.Marshal(stop)
	if err != nil {
		return err
	}
	in := taskv1.ChildrenRequest{Request: c.request, StopProof: raw}
	for _, child := range children {
		definition, err := json.Marshal(child.Task)
		if err != nil {
			return err
		}
		job, err := json.Marshal(child.Submission)
		if err != nil {
			return err
		}
		in.Children = append(in.Children, taskv1.ChildSubmission{Definition: definition, Job: job})
	}
	return c.http.Post(ctx, taskv1.ChildrenPath, taskv1.RouteClass, in, &taskv1.Ack{})
}

// PerformEffect invokes the configured actual effect consumer; no host-supplied reconciliation boolean is trusted.
func (c *Instrumental) PerformEffect(ctx context.Context, accepted task.Task, effect task.Effect, reconcile bool) (task.Effect, error) {
	if accepted.ID != c.request.TaskID || accepted.Scope.OwnerID != c.request.OwnerID || accepted.Scope.ProjectID != c.request.ProjectID {
		return task.Effect{}, task.ErrDenied
	}
	args := []byte(effect.Args)
	effect.Args = nil
	raw, err := json.Marshal(effect)
	if err != nil {
		return task.Effect{}, err
	}
	path := taskv1.PerformEffectPath
	if reconcile {
		path = taskv1.ReconcileEffectPath
	}
	var out taskv1.EffectResponse
	err = c.http.Post(ctx, path, taskv1.RouteClass, taskv1.EffectRequest{Request: c.request, Effect: raw, Args: args}, &out)
	if err != nil {
		return task.Effect{}, err
	}
	if json.Unmarshal(out.Effect, &effect) != nil {
		return task.Effect{}, task.ErrIntegrity
	}
	effect.Args = json.RawMessage(out.Args)
	return effect, nil
}

// ReadChildren fetches actual accepted child artifacts under the resumed parent lease.
func (c *Instrumental) ReadChildren(ctx context.Context, p ports.Proof, parent task.Task) ([]task.Task, error) {
	if !c.bound(parent, p) {
		return nil, task.ErrDenied
	}
	var out taskv1.ChildrenResponse
	if err := c.http.Post(ctx, taskv1.ChildReadPath, taskv1.RouteClass, c.request, &out); err != nil {
		return nil, err
	}
	children := make([]task.Task, len(out.Children))
	for i, raw := range out.Children {
		if json.Unmarshal(raw, &children[i]) != nil || children[i].Validate() != nil || !parent.ChildAllowed(children[i]) {
			return nil, task.ErrIntegrity
		}
	}
	return children, nil
}
