// Package instrumental defines the ports consumed by instrumental task execution.
package instrumental

import (
	"context"
	"encoding/json"

	task "github.com/shanja-glinka/agent-threads/services/main/internal/domain/instrumental"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
)

// Proof identifies the existing Orchestrator lease, never a second task scheduler.
type Proof struct {
	JobID, AttemptID, HostID string
	Fence                    int64
}

// Authority rechecks current role, administrative CLI grant and own connection
// for every protected action. Unavailable authority must fail closed.
type Authority interface {
	Check(context.Context, task.Task, task.Action) error
}

// Repository owns task snapshots and per-task effect CAS inside Orchestrator.
// Every mutation validates the current existing attempt lease and task identity.
type Repository interface {
	LoadTask(context.Context, string, string, string) (task.Task, error)
	SaveWorkspace(context.Context, Proof, task.Task, task.Snapshot) error
	ProposeEffect(context.Context, Proof, task.Task, task.Effect) (task.Effect, error)
	TransitionEffect(context.Context, Proof, task.Task, task.Effect, task.EffectState, json.RawMessage, bool) (task.Effect, error)
}

// StopRecorder stores a trusted host's runtime checkpoint under the current
// lease. A child wait requires this exact durable proof, never just exit status.
type StopRecorder interface {
	RecordTaskStop(context.Context, Proof, task.Task, task.StopProof) error
}

// RuntimeJournal durably records an isolated executor's proven stop before the
// worker asks the scheduler to release a parent slot.
type RuntimeJournal interface {
	RecordStop(context.Context, Proof, task.Task, task.Snapshot, Result) (task.StopProof, error)
}

// WorkspaceLease owns an exclusive fresh workspace. Capture is allowed only
// after the isolated executor proved its processes stopped; Close removes it.
type WorkspaceLease interface {
	Path() string
	ResourceBounded() bool
	Capture(context.Context) (task.Snapshot, error)
	Close() error
}

// Workspace restores real scoped bytes after full integrity validation.
type Workspace interface {
	Restore(context.Context, task.Task) (WorkspaceLease, error)
}

// Request is a deployment-approved tool command, never arbitrary browser argv.
type Request struct {
	Tool  string
	Input json.RawMessage
}

// Result requires semantic acceptance by the task owner after executor exit.
type Result struct {
	Output        json.RawMessage
	Stopped       bool
	RuntimeDigest string
}

// Executor enforces filesystem, process and network isolation. Unsupported
// platforms or requested destinations return ErrUnsupported before process start.
type Executor interface {
	Execute(context.Context, task.Task, WorkspaceLease, Request) (Result, error)
}

// EffectExecutor sends only one authorized precondition-bound logical effect.
// Its return error never proves no effect; reconciliation belongs to its owner.
// A noEffect reconciliation must durably fence every earlier in-flight send
// under the same lock Perform writes under, and return that fence in its
// receipt; Perform of a send carrying an older fence writes nothing.
type EffectExecutor interface {
	Perform(context.Context, task.Task, task.Effect) (json.RawMessage, error)
	Reconcile(context.Context, task.Task, task.Effect) (receipt json.RawMessage, completed, noEffect bool, err error)
}

// Acceptor is the domain owner; exit zero alone cannot accept a task result.
type Acceptor interface {
	Accept(context.Context, task.Task, task.Snapshot, Result) error
}

// Child associates a narrower accepted task with an existing scheduler submission.
type Child struct {
	Task       task.Task       `json:"task"`
	Submission orch.Submission `json:"submission"`
}

// ControlRepository is the durable task lifecycle, backed by the existing scheduler.
type ControlRepository interface {
	Repository
	StopRecorder
	AuthorizeTaskRead(context.Context, Proof, task.Task) error
	SubmitInstrumental(context.Context, task.Task, orch.Submission) (orch.Job, bool, error)
	AwaitInstrumentalChildren(context.Context, Proof, task.Task, task.StopProof, []Child) ([]orch.Job, error)
	CompleteInstrumental(context.Context, task.Task, string) error
}

// EffectConsumer performs/reconciles through the configured target owner, never raw transport assertion.
type (
	EffectConsumer interface {
		PerformEffect(context.Context, task.Task, task.Effect, bool) (task.Effect, error)
	}
	// ProposedEffect preserves exact JSON argument bytes across machine transport.
	ProposedEffect struct {
		Effect task.Effect `json:"effect"`
		Args   []byte      `json:"args"`
	}
	// ToolResult is the optional bounded proposal protocol of an explicitly admitted tool.
	ToolResult struct {
		Effects  []ProposedEffect `json:"effects,omitempty"`
		Children []Child          `json:"children,omitempty"`
	}
)

// ChildAdmission freezes narrower definitions in the accepted Core parent scope
// and returns, per child and in order, the scheduler submission of Core's own
// child hold in the frozen root envelope. No host-chosen funding is used.
type ChildAdmission interface {
	AdmitChildren(context.Context, task.Task, []task.Task) ([]orch.Submission, error)
}

// ChildConsumer commits the stopped parent wait before releasing the existing K slot.
type ChildConsumer interface {
	Children(context.Context, Proof, task.Task, task.StopProof, []Child) error
}

// ChildReader returns actual explicitly accepted child artifacts for a resumed
// parent under its current lease and narrower immutable task scope.
type ChildReader interface {
	ReadChildren(context.Context, Proof, task.Task) ([]task.Task, error)
}
