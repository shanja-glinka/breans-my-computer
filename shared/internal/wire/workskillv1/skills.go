// Package workskillv1 defines the shared request and receipt values for
// participant-facing Work skills. Bindings are held by the trusted host and
// are not part of a participant Call.
package workskillv1

import "encoding/json"

// Version is the protected host callback envelope version.
const Version = 1

// Participant operation names. They are stable across the host callback and the local work core.
const (
	OperationWorkList  = "work_list"
	OperationRead      = "work_read"
	OperationReceipt   = "work_receipt"
	OperationSend      = "work_send"
	OperationCondition = "work_condition"
	OperationPrepare   = "work_prepare"
	OperationCancel    = "work_cancel"

	// ReadProjectPathPeers returns currently authorized Work addresses for one local path wait.
	ReadProjectPathPeers = "project_path_peers"

	// Bounds applied before operation-specific decoding or store access.
	MaxRequestIDBytes      = 128
	MaxCallArgsBytes       = 60 << 10
	MaxReadPageBytes       = 64 << 10
	MaxWorkListBytes       = 16 << 10
	MaxCallsPerAttempt     = 512
	MaxReadBytesPerAttempt = 8 << 20
	MaxMessagesPerAttempt  = 8
	MaxMessageBytes        = 8 << 10
)

// WorkListArgs lists the current work's participants or items in bounded pages. It deliberately carries no actor, work,
// or attempt selector. A cursor is tied to the exact list version returned by the previous page.
type WorkListArgs struct {
	RequestID string `json:"request_id"`
	Kind      string `json:"kind"`
	Version   string `json:"version,omitempty"`
	Cursor    string `json:"cursor,omitempty"`
	MaxBytes  int    `json:"max_bytes,omitempty"`
}

// ReadArgs selects one bounded source page. Scope is always derived from the trusted execution request id in Binding.
type ReadArgs struct {
	RequestID  string `json:"request_id"`
	Operation  string `json:"operation"`
	ItemID     string `json:"item_id,omitempty"`
	SourceKind string `json:"source_kind,omitempty"`
	SourceID   string `json:"source_id,omitempty"`
	Version    string `json:"version,omitempty"`
	Cursor     string `json:"cursor,omitempty"`
	MaxBytes   int    `json:"max_bytes,omitempty"`
}

// ReceiptArgs retrieves a receipt previously issued to this attempt.
type ReceiptArgs struct {
	RequestID         string `json:"request_id"`
	OriginalRequestID string `json:"original_request_id"`
	ReceiptID         string `json:"receipt_id,omitempty"`
}

// SendArgs sends a peer message as the participant bound to this call.
type SendArgs struct {
	RequestID  string `json:"request_id"`
	To         string `json:"to"`
	Kind       string `json:"kind"`
	Text       string `json:"text"`
	ReplyTo    string `json:"reply_to,omitempty"`
	QuestionID string `json:"question_id,omitempty"`
}

// ConditionArgs records an interpreted condition as the bound participant.
type ConditionArgs struct {
	RequestID      string `json:"request_id"`
	RootItemID     string `json:"root_item_id"`
	MessageID      string `json:"message_id,omitempty"`
	Interpretation string `json:"interpretation"`
}

// PrepareArgs stages a validated structured action for application only after the trusted terminal report succeeds.
type PrepareArgs struct {
	RequestID         string           `json:"request_id"`
	Action            json.RawMessage  `json:"action"`
	ExpectedRevisions map[string]int64 `json:"expected_revisions,omitempty"`
}

// CancelArgs cancels this attempt's pending staged action; it has no selector to prevent cancelling another attempt's work.
type CancelArgs struct {
	RequestID string `json:"request_id"`
}

// ReceiptNotice is the bounded correction summary of one prior native receipt. The caller can fetch the full typed receipt
// with work_receipt using both request id and receipt id.
type ReceiptNotice struct {
	RequestID string     `json:"request_id"`
	ReceiptID string     `json:"receipt_id"`
	Status    CallStatus `json:"status"`
	Effect    Effect     `json:"effect"`
	Code      string     `json:"code,omitempty"`
	Message   string     `json:"message,omitempty"`
	Field     string     `json:"field,omitempty"`
	TargetID  string     `json:"target_id,omitempty"`
	Recovery  []string   `json:"recovery,omitempty"`
}

// OpenResult acknowledges the native catalog installed for this host attempt and includes bounded recovery notices from
// recent attempts of the same participant.
type OpenResult struct {
	CatalogVersion string          `json:"catalog_version"`
	SkillNames     []string        `json:"skill_names"`
	RecentReceipts []ReceiptNotice `json:"recent_receipts,omitempty"`
	// SchemaKind is the action schema the attempt was frozen with (work.SchemaKind*), omitted for an attempt of the first schema. The host offers the
	// journal of decisions in the tools of the attempt only from it (IMPL-071, D-147).
	SchemaKind string `json:"schema_kind,omitempty"`
	// RoleImageOutput is set when the role of the attempt holds a tool on this computer that returns a PNG to the model (ImageOutputVersion 1) and
	// that the owner has not refused (D-137).
	// The host gives only such an attempt (or one that may read a file of the Work as an image) the image allowance of its CLI and keeps no CLI
	// session of it (IMPL-073, D-156 point 6); omitted, the attempt is a text turn and the host drops any image of a role tool.
	RoleImageOutput bool `json:"role_image_output,omitempty"`
	// ProjectWorkspace requires this host binding to resolve its attempt-specific folder before launching the CLI.
	ProjectWorkspace bool `json:"project_workspace,omitempty"`
	Trial            bool `json:"trial,omitempty"`
	// Lead is set for the representative of the Work: it alone is offered return_part beside the cooperator of an engineering Work (D-246).
	Lead bool `json:"lead,omitempty"`
	// Engineer is set while the Work has the engineering contract (D-244): the cooperator is offered stop_part, return_part, accept and decision
	// only then, so a Work with an earlier instruction keeps the tools that instruction was written for.
	Engineer bool `json:"engineer,omitempty"`
}

// FeatureProjectWorkspaceV1 reports that the Work core negotiates project workspace support when a host opens a native attempt.
const FeatureProjectWorkspaceV1 = "work_project_workspace_v1"

// AttemptRef identifies the Work attempt to which a trusted host binding
// belongs. The participant does not choose this value in a skill call.
type AttemptRef struct {
	WorkID             string `json:"work_id"`
	ExecutionRequestID string `json:"execution_request_id"`
	// Personal reports that Core confirmed the owner was the only person in the Work.
	Personal bool `json:"personal,omitempty"`
	// Lead reports that Core admitted the turn for the participant that leads the Work.
	Lead bool `json:"lead,omitempty"`
}

// Binding is host-held authority for one active participant attempt. Host
// attempt, fence, and generation values are supplied by the trusted host and
// must never be accepted from participant-controlled arguments.
type Binding struct {
	Ref            AttemptRef `json:"ref"`
	HostAttemptID  string     `json:"host_attempt_id"`
	HostFence      string     `json:"host_fence"`
	HostGeneration int64      `json:"host_generation"`
}

// Call is one idempotent participant skill request. Args contains the exact
// operation-specific JSON object, including identifiers without rewriting.
type Call struct {
	RequestID string          `json:"request_id"`
	Operation string          `json:"operation"`
	Args      json.RawMessage `json:"args"`
}

// CallStatus distinguishes completed immediate effects, staged work, a
// refusal, and an outcome the caller cannot yet know.
type CallStatus string

// Participant call statuses preserve the distinction between an immediate effect and a staged action.
const (
	StatusApplied CallStatus = "applied"
	StatusPending CallStatus = "pending"
	StatusRefused CallStatus = "refused"
	StatusUnknown CallStatus = "unknown"
)

// Effect reports whether the requested domain effect committed, did not
// commit, or has an unknown outcome.
type Effect string

// Participant effect values report application separately from the success of the callback transport.
const (
	EffectNone      Effect = "none"
	EffectCommitted Effect = "committed"
	EffectUnknown   Effect = "unknown"
)

// Response is the durable receipt returned for a Call. Refusals identify the
// relevant field or target and give recovery actions; Data carries the typed
// result of an applied or pending operation.
type Response struct {
	RequestID string          `json:"request_id"`
	ReceiptID string          `json:"receipt_id"`
	Status    CallStatus      `json:"status"`
	Effect    Effect          `json:"effect"`
	Code      string          `json:"code,omitempty"`
	Message   string          `json:"message,omitempty"`
	Field     string          `json:"field,omitempty"`
	TargetID  string          `json:"target_id,omitempty"`
	Recovery  []string        `json:"recovery,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
}
