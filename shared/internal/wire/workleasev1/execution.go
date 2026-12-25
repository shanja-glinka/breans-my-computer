package workleasev1

import (
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// LocalInputVersion negotiates bound native input and pre-terminal native IDs.
const LocalInputVersion = 2

// LocalInput carries the exact authorized bytes for a native writer.
// Attachment IDs refer to separately authorized local content.
type LocalInput struct {
	Text          string   `json:"text"`
	Context       string   `json:"context,omitempty"`
	AttachmentIDs []string `json:"attachmentIds,omitempty"`
	Digest        string   `json:"digest"`
}

// InputDigest hashes the text, context and ordered attachment IDs.
func (i LocalInput) InputDigest() (string, error) {
	i.Digest = ""
	return DigestOf(i)
}

// Validate checks the byte limit and the binding to the offered input.
func (i LocalInput) Validate() error {
	if len(i.Text)+len(i.Context) > MaxTextBytes || !utf8.ValidString(i.Text) || !utf8.ValidString(i.Context) ||
		(i.Text == "" && len(i.AttachmentIDs) == 0) || len(i.AttachmentIDs) > MaxBatch || !ValidIDs(i.AttachmentIDs...) {
		return ErrInvalid
	}
	digest, err := i.InputDigest()
	if err != nil || digest != i.Digest {
		return ErrInvalid
	}
	return nil
}

// Attempt names the broker's local execution and the fixed request digest.
type Attempt struct {
	Scope              WorkScope `json:"scope"`
	LeaseID            string    `json:"leaseId"`
	ExecutionRequestID string    `json:"executionRequestId"`
	RequestDigest      string    `json:"requestDigest"`
}

func (a Attempt) valid() bool {
	return a.Scope.Valid() && ValidIDs(a.LeaseID, a.ExecutionRequestID) && ValidDigest(a.RequestDigest)
}

// StartRequest offers an already-journaled input and a Core-issued route grant.
type StartRequest struct {
	wire.Header
	Attempt
	Grant        RouteGrant       `json:"grant"`
	TurnID       string           `json:"turnId"`
	ItemID       string           `json:"itemId"`
	InputID      string           `json:"inputId"`
	WorkSeq      int64            `json:"workSeq"`
	StopEpoch    int64            `json:"stopEpoch"`
	PauseEpoch   int64            `json:"pauseEpoch"`
	Participant  ParticipantGrant `json:"participant"`
	Context      ContextKey       `json:"context"`
	TokenCap     int64            `json:"tokenCap"`
	SlotHint     string           `json:"slotHint,omitempty"`
	ResourceIDs  []string         `json:"resourceIds"`
	LocalVersion int              `json:"localVersion,omitempty"`
	Payload      *LocalInput      `json:"payload,omitempty"`
	Manifest     *ManifestV1      `json:"manifest,omitempty"`
}

// Validate binds route, participant, context and budget hints to a local offer.
func (r StartRequest) Validate() error {
	if !r.valid() || r.Grant.Route != RouteLocal || r.Scope != r.Grant.Scope ||
		!r.Grant.Contains(r.ExecutionRequestID) || !ValidIDs(r.TurnID, r.ItemID, r.InputID) ||
		r.WorkSeq < 1 || r.StopEpoch < 0 || r.PauseEpoch < 0 || !r.Participant.valid() ||
		!r.Context.Valid() || r.Context.WorkID != r.Scope.WorkID || r.Context.ItemID != r.ItemID ||
		r.Context.ParticipantID != r.Participant.ParticipantID || r.Context.ManifestDigest != r.Participant.ManifestDigest ||
		r.TokenCap < 1 || (r.SlotHint != "" && !ValidIDs(r.SlotHint)) ||
		len(r.ResourceIDs) > MaxBatch || !ValidIDs(r.ResourceIDs...) {
		return ErrInvalid
	}
	if r.LocalVersion == 0 && r.Payload == nil && r.Manifest == nil {
		return nil
	}
	if r.LocalVersion != LocalInputVersion || r.Payload == nil || r.Payload.Validate() != nil ||
		r.Manifest == nil || wire.CheckVersion(r.Manifest.V) != nil || r.Manifest.Validate() != nil ||
		r.Manifest.Scope != r.Scope || r.Manifest.Participant != r.Participant {
		return ErrInvalid
	}
	digest, err := r.StartDigest()
	if err != nil || digest != r.RequestDigest {
		return ErrInvalid
	}
	return nil
}

// StartDigest hashes the frozen v2 offer including manifest and input.
func (r StartRequest) StartDigest() (string, error) {
	r.RequestDigest = ""
	return DigestOf(r)
}

// ValidateForLocalVersion authorizes an offer against the negotiated broker
// version. Validate alone also reads historical offers.
func (r StartRequest) ValidateForLocalVersion(pinned int) error {
	if wire.CheckVersion(r.V) != nil || r.LocalVersion != pinned {
		return ErrInvalid
	}
	return r.Validate()
}

// StatusRequest asks for the last durable state of an exact local attempt.
type StatusRequest struct {
	wire.Header
	Attempt
	LocalVersion int `json:"localVersion,omitempty"`
}

// Validate checks the identity of the lookup.
func (r StatusRequest) Validate() error {
	if !r.valid() || (r.LocalVersion != 0 && r.LocalVersion != LocalInputVersion) {
		return ErrInvalid
	}
	return nil
}

// MatchesPinnedAttempt checks this request against the version and identity
// persisted by the broker for the attempt.
func (r StatusRequest) MatchesPinnedAttempt(attempt Attempt, localVersion int) bool {
	return wire.CheckVersion(r.V) == nil && r.Validate() == nil && r.Attempt == attempt && r.LocalVersion == localVersion
}

// CancelRequest withdraws one attempt, including before any Start arrived.
type CancelRequest struct {
	StatusRequest
	OperationID string `json:"operationId"`
	CancelEpoch int64  `json:"cancelEpoch"`
}

// Validate checks the attempt and the new cancel fence.
func (r CancelRequest) Validate() error {
	if r.CancelEpoch < 1 || !ValidIDs(r.OperationID) {
		return ErrInvalid
	}
	return r.StatusRequest.Validate()
}

// WaitChangesRequest asks for changes of one attempt after an observed version.
type WaitChangesRequest struct {
	StatusRequest
	AfterVersion int64 `json:"afterVersion"`
	WaitMS       int64 `json:"waitMs"`
}

// Validate checks a bounded, monotonic wait request.
func (r WaitChangesRequest) Validate() error {
	if r.AfterVersion < 0 || r.WaitMS < 1 || r.WaitMS > 20_000 {
		return ErrInvalid
	}
	return r.StatusRequest.Validate()
}

// Stage identifies a durable phase of the broker's attempt journal.
type Stage string

const (
	// Accepted records the offer before a write intent.
	Accepted Stage = "accepted"
	// Starting records a durable write intent.
	Starting Stage = "starting"
	// Running records a verified running provider turn.
	Running Stage = "running"
	// Terminal records a final or unknown outcome for a physical attempt.
	Terminal Stage = "terminal"
	// StoppedBeforeStart records a previously committed stop fence.
	StoppedBeforeStart Stage = "stopped_before_start"
)

// LocalState answers Start, Status and WaitChanges with a monotonic state version.
type LocalState struct {
	wire.Header
	Attempt
	Version      int64            `json:"version"`
	Stage        Stage            `json:"stage"`
	Intent       *WriteIntent     `json:"startIntent,omitempty"`
	Terminal     *LocalTerminalV1 `json:"terminal,omitempty"`
	LocalVersion int              `json:"localVersion,omitempty"`
	// NativeTurnID is the broker-confirmed provider ID while a v2 turn is running.
	NativeTurnID string `json:"nativeTurnId,omitempty"`
}

// Validate rejects incomplete writer state and terminal reports of another attempt.
func (s LocalState) Validate() error {
	if !s.valid() || s.Version < 1 {
		return ErrInvalid
	}
	if s.Intent != nil && !s.Intent.valid() {
		return ErrInvalid
	}
	switch s.LocalVersion {
	case 0:
		if s.NativeTurnID != "" {
			return ErrInvalid
		}
	case LocalInputVersion:
		if (s.Stage == Running && !ValidIDs(s.NativeTurnID)) || (s.Stage != Running && s.NativeTurnID != "") {
			return ErrInvalid
		}
	default:
		return ErrInvalid
	}
	switch s.Stage {
	case Accepted:
		if s.Intent == nil && s.Terminal == nil {
			return nil
		}
	case Starting, Running:
		if s.Intent != nil && s.Terminal == nil {
			return nil
		}
	case Terminal, StoppedBeforeStart:
		if s.Terminal != nil && s.Terminal.ExecutionRequestID == s.ExecutionRequestID &&
			wire.CheckVersion(s.Terminal.V) == nil && s.Terminal.Validate() == nil &&
			(s.Terminal.FinalActionKey == nil || s.Terminal.FinalActionKey.WorkID == s.Scope.WorkID) &&
			s.matchesNoSend() &&
			(s.Stage != StoppedBeforeStart || s.Terminal.EndState == NotStarted) {
			return nil
		}
	}
	return ErrInvalid
}

func (s LocalState) matchesNoSend() bool {
	proof := s.Terminal.NoSendProof
	if proof == nil {
		return true
	}
	if s.LocalVersion == 0 && proof.Scope == nil && proof.ExecutionRequestID == "" && proof.OperationID == "" {
		return true
	}
	if proof.Scope == nil || *proof.Scope != s.Scope || proof.ExecutionRequestID != s.ExecutionRequestID || !ValidIDs(proof.OperationID) {
		return false
	}
	return s.Intent == nil || (proof.OperationID == s.Intent.OperationID && proof.WriterGeneration == s.Intent.WriterGeneration)
}

// MatchesStatus binds the reply to the requested attempt and its pinned version.
func (s LocalState) MatchesStatus(r StatusRequest) bool {
	return wire.CheckVersion(s.V) == nil && s.Validate() == nil && r.MatchesPinnedAttempt(s.Attempt, s.LocalVersion)
}

// MatchesWait binds this observation to a wait for a pinned attempt.
func (s LocalState) MatchesWait(r WaitChangesRequest) bool {
	return r.Validate() == nil && s.MatchesStatus(r.StatusRequest) && s.Version >= r.AfterVersion
}

// MatchesStop checks a stopped observation against the pinned attempt and
// the exact Stop fence that prevented a writer intent from being created.
func (s LocalState) MatchesStop(attempt Attempt, localVersion int, f StopFence) bool {
	if wire.CheckVersion(s.V) != nil || wire.CheckVersion(f.V) != nil || f.Validate() != nil ||
		s.Validate() != nil || s.Attempt != attempt || s.LocalVersion != localVersion || s.Scope != f.Scope ||
		s.Terminal == nil || !s.matchesNoSendOperation(f.OperationID) {
		return false
	}
	return s.Terminal.NoSendProof == nil || s.Terminal.NoSendProof.BrokerInstance == f.Host.BrokerInstance
}

func (s LocalState) matchesNoSendOperation(operationID string) bool {
	if s.Terminal == nil || s.Intent != nil || s.Terminal.NoSendProof == nil {
		return true
	}
	proof := s.Terminal.NoSendProof
	if s.LocalVersion == 0 && proof.Scope == nil {
		return true
	}
	return proof.OperationID == operationID
}

// CancelResponse joins an exact cancel operation to the observed local state.
type CancelResponse struct {
	LocalState
	OperationID  string `json:"operationId"`
	CancelEpoch  int64  `json:"cancelEpoch"`
	CancelDigest string `json:"cancelDigest"`
}

// Validate checks the cancellation receipt and its reported state.
func (r CancelResponse) Validate() error {
	if !ValidIDs(r.OperationID) || r.CancelEpoch < 1 || !ValidDigest(r.CancelDigest) {
		return ErrInvalid
	}
	if !r.matchesNoSendOperation(r.OperationID) {
		return ErrInvalid
	}
	return r.LocalState.Validate()
}

// Matches reports whether the receipt answers the exact cancel request.
func (r CancelResponse) Matches(req CancelRequest) bool {
	digest, err := DigestOf(req)
	return err == nil && wire.CheckVersion(r.V) == nil && wire.CheckVersion(req.V) == nil && req.Validate() == nil && r.Validate() == nil &&
		r.MatchesStatus(req.StatusRequest) && r.OperationID == req.OperationID &&
		r.CancelEpoch == req.CancelEpoch && r.CancelDigest == digest
}
