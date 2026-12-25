package taskv1

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// RouteClass is isolated from ordinary conversation task machine contracts.
const RouteClass = "instrumental_tasks"

// Private machine paths of instrumental task control.
const (
	AuthorizePath       = "/internal/v1/instrumental-tasks:authorize"
	SubmitPath          = "/internal/v1/instrumental-tasks:submit"
	ReadPath            = "/internal/v1/instrumental-tasks:read"
	WorkspacePath       = "/internal/v1/instrumental-tasks:workspace"
	PerformEffectPath   = "/internal/v1/instrumental-tasks:perform-effect"
	ReconcileEffectPath = "/internal/v1/instrumental-tasks:reconcile-effect"
	EffectPath          = "/internal/v1/instrumental-tasks:effect"
	StopPath            = "/internal/v1/instrumental-tasks:stop"
	ChildrenPath        = "/internal/v1/instrumental-tasks:children"
	AcceptPath          = "/internal/v1/instrumental-tasks:accept"
)

// AuthorizationResponse represents a fresh protected-action decision.
type AuthorizationResponse struct {
	Version int  `json:"v"`
	Allowed bool `json:"allowed"`
}

// SubmitResponse identifies the existing scheduler job, including idempotent replay.
type SubmitResponse struct {
	Version int             `json:"v"`
	Job     json.RawMessage `json:"job"`
	Created bool            `json:"created"`
}

// StopRequest records the host's actual durable isolated-runtime checkpoint.
type StopRequest struct {
	Request
	StopProof json.RawMessage `json:"stopProof"`
}

// Ack acknowledges a durable task operation.
type Ack struct {
	Version int `json:"v"`
}

// ContractVersion implements the machine transport version boundary.
func (r Request) ContractVersion() int { return r.Version }

// ContractVersion implements the machine transport version boundary.
func (r AuthorizationRequest) ContractVersion() int { return r.Version }

// ContractVersion implements the machine transport version boundary.
func (r AuthorizationResponse) ContractVersion() int { return r.Version }

// ContractVersion implements the machine transport version boundary.
func (r TaskResponse) ContractVersion() int { return r.Version }

// ContractVersion implements the machine transport version boundary.
func (r SubmitRequest) ContractVersion() int { return r.Version }

// ContractVersion implements the machine transport version boundary.
func (r SubmitResponse) ContractVersion() int { return r.Version }

// ContractVersion implements the machine transport version boundary.
func (r EffectResponse) ContractVersion() int { return r.Version }

// ContractVersion implements the machine transport version boundary.
func (r CompletionRequest) ContractVersion() int { return r.Version }

// ContractVersion implements the machine transport version boundary.
func (r Ack) ContractVersion() int { return r.Version }

// AdmitChildrenPath accepts narrower definitions in Core before scheduler intake.
const AdmitChildrenPath = "/internal/v1/instrumental-tasks:admit-children"

// ChildAuthorizationRequest binds each definition to an exact accepted parent.
type ChildAuthorizationRequest struct {
	Version  int                  `json:"v"`
	Parent   AuthorizationRequest `json:"parent"`
	Children []json.RawMessage    `json:"children"`
}

// ContractVersion implements machine contract validation.
func (r ChildAuthorizationRequest) ContractVersion() int { return r.Version }

// ChildReadPath returns actual accepted child artifacts for one current parent lease.
const ChildReadPath = "/internal/v1/instrumental-tasks:read-children"

// ChildrenResponse contains only exact narrower completed task artifacts.
type ChildrenResponse struct {
	Version  int               `json:"v"`
	Children []json.RawMessage `json:"children"`
}

// ContractVersion implements machine version validation.
func (r ChildrenResponse) ContractVersion() int { return r.Version }

// ChildHold is Core's own product hold of one admitted child task: its
// child-category authority in the frozen root family, its reservation key
// ("task:<childId>"), the admitted input size and its queue deadline.
type ChildHold struct {
	TaskID         string                  `json:"taskId"`
	ReservationKey string                  `json:"reservationKey"`
	InputBytes     int64                   `json:"inputBytes"`
	Authority      *wire.ProviderAuthority `json:"authority"`
	DeadlineAt     time.Time               `json:"deadlineAt"`
}

// ChildAdmissionResponse answers AdmitChildrenPath with one hold per child,
// in request order, and Core's execution authority epoch (MSA-T17). A child
// beyond the root envelope fails the whole request without a hold.
type ChildAdmissionResponse struct {
	Version        int         `json:"v"`
	AuthorityEpoch int64       `json:"authorityEpoch"`
	Children       []ChildHold `json:"children"`
}

// ContractVersion implements machine version validation.
func (r ChildAdmissionResponse) ContractVersion() int { return r.Version }

// ReleaseUnsentPath returns the product hold of a task whose job ended with
// every attempt proven unsent; possible or measured spending stays held.
const ReleaseUnsentPath = "/internal/v1/instrumental-tasks:release-unsent"

// TopicReleaseUnsent is the Orchestrator outbox topic that carries
// ReleaseUnsentRequest to Core after such a job ended.
const TopicReleaseUnsent = "core.task.release_unsent"

// ProofNoSend is the only accepted proof of ReleaseUnsentRequest.
const ProofNoSend = "no_send"

// ReleaseUnsentRequest names the task, the job that held its permit and the
// Orchestrator's proof that no attempt of that job covered by the hold
// ReservationKey may have sent. An empty JobID proves that no job of the task
// was ever stored; an empty ReservationKey names the task's first hold.
type ReleaseUnsentRequest struct {
	Version        int    `json:"v"`
	TaskID         string `json:"taskId"`
	JobID          string `json:"jobId"`
	ReservationKey string `json:"reservationKey,omitempty"`
	Proof          string `json:"proof"`
}

// ContractVersion implements machine version validation.
func (r ReleaseUnsentRequest) ContractVersion() int { return r.Version }

// ReservationKey is Core's product ledger key of a task's first hold.
func ReservationKey(taskID string) string { return "task:" + taskID }

// ResumeReservationKey names the hold of a task job resumed after its
// children: the first attempt after the wait spends it. An earlier attempt's
// possibly spent hold is never reused.
func ResumeReservationKey(taskID string, attemptNo int64) string {
	return ReservationKey(taskID) + ":a" + strconv.FormatInt(attemptNo, 10)
}

// ReservationAttempt returns the first attempt number a hold of taskID
// covers: 1 for the task's first hold, N for its resume hold "task:<id>:aN".
func ReservationAttempt(taskID, key string) (int64, bool) {
	if key == ReservationKey(taskID) {
		return 1, true
	}
	suffix, ok := strings.CutPrefix(key, ReservationKey(taskID)+":a")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(suffix, 10, 64)
	if err != nil || n < 2 || strconv.FormatInt(n, 10) != suffix {
		return 0, false
	}
	return n, true
}

// ResumeHoldPath asks Core for the resume hold of a task job whose earlier
// attempt waited for its children.
const ResumeHoldPath = "/internal/v1/instrumental-tasks:resume-hold"

// ResumeHoldRequest names the task, its owner scope and the resume hold key.
type ResumeHoldRequest struct {
	Version        int    `json:"v"`
	TaskID         string `json:"taskId"`
	OwnerID        string `json:"ownerId"`
	ProjectID      string `json:"projectId"`
	ReservationKey string `json:"reservationKey"`
}

// ContractVersion implements machine version validation.
func (r ResumeHoldRequest) ContractVersion() int { return r.Version }
