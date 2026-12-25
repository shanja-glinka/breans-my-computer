// Package taskv1 defines private, versioned instrumental task DTOs.
// It carries no credentials, provider native handles or executable argv.
package taskv1

import "encoding/json"

// Version identifies this machine contract.
const Version = 1

// Proof identifies one existing Orchestrator attempt and fencing lease.
type Proof struct {
	JobID     string `json:"jobId"`
	AttemptID string `json:"attemptId"`
	HostID    string `json:"hostId"`
	Fence     int64  `json:"fence"`
}

// Request names the accepted task and scope; actor identity is authenticated
// independently by the receiving service, never inferred from this DTO.
type Request struct {
	Version   int    `json:"v"`
	TaskID    string `json:"taskId"`
	OwnerID   string `json:"ownerId"`
	ProjectID string `json:"projectId"`
	Proof     Proof  `json:"proof"`
}

// AuthorizationRequest asks Core to recheck current role, administrative CLI
// grant and the owner's exact connection for the named protected action.
type AuthorizationRequest struct {
	Version          int    `json:"v"`
	TaskID           string `json:"taskId"`
	TaskVersion      int64  `json:"taskVersion"`
	OwnerID          string `json:"ownerId"`
	ProjectID        string `json:"projectId"`
	ConnectionID     string `json:"connectionId"`
	CLIGrantID       string `json:"cliGrantId"`
	Action           string `json:"action"`
	DefinitionDigest string `json:"definitionDigest"`
	Proof            Proof  `json:"proof"`
}

// TaskResponse is one admitted immutable task with actual scoped file bytes.
type TaskResponse struct {
	Version int             `json:"v"`
	Task    json.RawMessage `json:"task"`
}

// SubmitRequest is a task-domain submission, separate from conversation replies.
// The authenticated owner and admission authority accept Definition and Job.
type SubmitRequest struct {
	Version    int             `json:"v"`
	Definition json.RawMessage `json:"definition"`
	Job        json.RawMessage `json:"job"`
}

// WorkspaceRequest updates the accepted workspace with its previous digest.
type WorkspaceRequest struct {
	Request
	Snapshot       json.RawMessage `json:"snapshot"`
	PreviousDigest string          `json:"previousDigest"`
}

// EffectRequest journals a logical mutation before performing it.
type EffectRequest struct {
	Request
	Effect     json.RawMessage `json:"effect"`
	Args       []byte          `json:"args"`
	NextState  string          `json:"nextState,omitempty"`
	Receipt    json.RawMessage `json:"receipt,omitempty"`
	Reconciled bool            `json:"reconciled,omitempty"`
}

// EffectResponse returns durable task-local state after a CAS mutation.
type EffectResponse struct {
	Version int             `json:"v"`
	Effect  json.RawMessage `json:"effect"`
	Args    []byte          `json:"args"`
}

// ChildSubmission carries a narrower task and its existing scheduler job.
type ChildSubmission struct {
	Definition json.RawMessage `json:"definition"`
	Job        json.RawMessage `json:"job"`
}

// ChildrenRequest releases the parent slot only after physical process stop is
// proven by the trusted host and the durable child wait has committed.
type ChildrenRequest struct {
	Request
	StopProof json.RawMessage   `json:"stopProof"`
	Children  []ChildSubmission `json:"children"`
}

// CompletionRequest is explicit task-domain acceptance of an exact revision.
// It is never emitted merely because a provider process exited successfully.
type CompletionRequest struct {
	Version        int    `json:"v"`
	TaskID         string `json:"taskId"`
	OwnerID        string `json:"ownerId"`
	ProjectID      string `json:"projectId"`
	SnapshotDigest string `json:"snapshotDigest"`
	TaskVersion    int64  `json:"taskVersion"`
}
