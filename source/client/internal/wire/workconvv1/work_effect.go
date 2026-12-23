package workconvv1

import (
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// WorkEffectProtocol identifies protected Work helper provenance.
const WorkEffectProtocol = "work_effect_helper_v1"

// EffectCommitPath is the Core-to-Messenger final COMMIT route.
const EffectCommitPath = wire.MachinePathPrefix + "work-assistant:commit"

// EffectCommitRouteClass scopes the machine assertion for final COMMIT.
const EffectCommitRouteClass = "work-effect-commit"

// EffectAuthorityPath is the Orchestrator-to-Messenger prepare and hold route.
const EffectAuthorityPath = wire.MachinePathPrefix + "work-assistant:effect-authority"

// EffectAuthorityRouteClass scopes the prepare and hold machine assertion.
const EffectAuthorityRouteClass = "work-effect-authority"

// EffectIntentKey identifies the authorized human effect independently of CallID.
type EffectIntentKey struct {
	OwnerID        string `json:"ownerId"`
	WorkID         string `json:"workId"`
	OwnerBasisID   string `json:"ownerBasisId"`
	RootItemID     string `json:"rootItemId"`
	EffectKind     string `json:"effectKind"`
	AuthorizedSlot string `json:"authorizedSlot"`
}

// Valid checks the identity of one owner-authorized effect slot.
func (k EffectIntentKey) Valid() bool {
	return workleasev1.ValidIDs(k.OwnerID, k.WorkID, k.OwnerBasisID, k.RootItemID, k.EffectKind, k.AuthorizedSlot)
}

// EffectBasis is Core's authoritative accepted input boundary for one effect.
type EffectBasis struct {
	Intent                   EffectIntentKey             `json:"intentKey"`
	Scope                    workleasev1.WorkScope       `json:"scope"`
	InputSet                 workleasev1.InputSetReceipt `json:"inputSet"`
	WorkEffectBasisID        string                      `json:"workEffectBasisId"`
	ActualInputID            string                      `json:"actualInputId"`
	DecisionID               string                      `json:"decisionId,omitempty"`
	ThroughWorkSeq           int64                       `json:"throughWorkSeq"`
	ThroughMessengerPosition int64                       `json:"throughMessengerPosition"`
	SemanticDigest           string                      `json:"semanticDigest"`
	RoleDigest               string                      `json:"roleDigest"`
}

// Valid requires an explicit owner basis, never choice, reaction or schedule alone.
func (b EffectBasis) Valid() bool {
	if !b.Intent.Valid() || !b.Scope.Valid() || b.Intent.WorkID != b.Scope.WorkID || b.Intent.OwnerID != b.Scope.OwnerID ||
		!b.InputSet.Valid() || b.InputSet.ActionKey.WorkID != b.Scope.WorkID ||
		!workleasev1.ValidIDs(b.WorkEffectBasisID, b.ActualInputID) || b.ThroughMessengerPosition < 1 ||
		!workleasev1.ValidDigest(b.SemanticDigest) || !workleasev1.ValidDigest(b.RoleDigest) ||
		b.ThroughWorkSeq < b.InputSet.Inputs[len(b.InputSet.Inputs)-1].WorkSeq {
		return false
	}
	for _, input := range b.InputSet.Inputs {
		if input.InputID != b.ActualInputID || input.OwnerID != b.Scope.OwnerID || input.OriginalAuthor != b.Scope.OwnerID {
			continue
		}
		if b.DecisionID != "" {
			return workleasev1.ValidIDs(b.DecisionID) && b.Intent.OwnerBasisID == b.DecisionID &&
				(input.SourceKind == workleasev1.OwnerMessage || input.SourceKind == workleasev1.LinkedReply)
		}
		return input.SourceKind == workleasev1.OwnerMessage && b.Intent.OwnerBasisID == b.ActualInputID
	}
	return false
}

// EffectBinding freezes the parent fence and the identities allocated before
// any Core run or provider job can exist.
type EffectBinding struct {
	wire.Header
	Basis            EffectBasis            `json:"basis"`
	Helper           workbridgev1.HelperKey `json:"helper"`
	OperationID      string                 `json:"operationId"`
	SenderRequestID  string                 `json:"senderRequestId"`
	RequesterID      string                 `json:"requesterId"`
	PayerID          string                 `json:"payerId"`
	RepresentativeID string                 `json:"representativeId"`
	HolderID         string                 `json:"holderId"`
	StopEpoch        int64                  `json:"stopEpoch"`
	CancelEpoch      int64                  `json:"cancelEpoch"`
}

// Validate checks the frozen parent and helper allocation identities.
func (r EffectBinding) Validate() error {
	if !r.Basis.Valid() || !r.Helper.Valid() ||
		!workleasev1.ValidIDs(r.OperationID, r.SenderRequestID, r.RequesterID, r.PayerID, r.RepresentativeID, r.HolderID) ||
		r.StopEpoch < 0 || r.CancelEpoch < 0 {
		return workleasev1.ErrInvalid
	}
	return nil
}

// EffectProvenance carries Work's proof into the existing phase 1c effect ledger.
type EffectProvenance struct {
	WorkEffectBasisID string `json:"workEffectBasisId"`
	HelperID          string `json:"helperId"`
	AttemptID         string `json:"attemptId"`
	ProofDigest       string `json:"proofDigest"`
}

// Valid checks the committed helper, attempt and proof identities.
func (p EffectProvenance) Valid() bool {
	return workleasev1.ValidIDs(p.WorkEffectBasisID, p.HelperID, p.AttemptID) && workleasev1.ValidDigest(p.ProofDigest)
}

// EffectAuthorityRequest carries either a fresh preflight or a bound COMMIT.
type EffectAuthorityRequest struct {
	wire.Header
	Binding       EffectBinding         `json:"binding"`
	Provenance    EffectProvenance      `json:"provenance"`
	Host          workleasev1.HostScope `json:"host"`
	Phase         string                `json:"phase"`
	AttemptFence  int64                 `json:"attemptFence"`
	EffectGrantID string                `json:"effectGrantId,omitempty"`
	EffectFence   int64                 `json:"effectFence,omitempty"`
	WriterFence   int64                 `json:"writerFence,omitempty"`
	PreflightID   string                `json:"preflightId,omitempty"`
	CommitNonce   string                `json:"commitNonce,omitempty"`
	ArgsDigest    string                `json:"argsDigest"`
}

// Validate enforces phase-specific evidence and an identical helper binding.
func (r EffectAuthorityRequest) Validate() error {
	if wire.CheckVersion(r.Binding.V) != nil || r.Binding.Validate() != nil || !r.Provenance.Valid() ||
		r.Provenance.HelperID != r.Binding.Helper.HelperID || r.Provenance.WorkEffectBasisID != r.Binding.Basis.WorkEffectBasisID ||
		!r.Host.Valid() || r.AttemptFence < 1 || !workleasev1.ValidDigest(r.ArgsDigest) {
		return workleasev1.ErrInvalid
	}
	switch r.Phase {
	case "prepare":
		if r.EffectGrantID == "" && r.EffectFence == 0 && r.WriterFence == 0 && r.PreflightID == "" && r.CommitNonce == "" {
			return nil
		}
	case "commit":
		if workleasev1.ValidIDs(r.EffectGrantID, r.PreflightID, r.CommitNonce) && r.EffectFence > 0 && r.WriterFence > 0 {
			return nil
		}
	}
	return workleasev1.ErrInvalid
}

// EffectAuthorityReceipt reports a PREPARE decision or an intermediate hold.
// Only EffectCommitReceipt on the final route conveys a released decision.
type EffectAuthorityReceipt struct {
	wire.Header
	RequestDigest string `json:"requestDigest"`
	Phase         string `json:"phase"`
	Outcome       string `json:"outcome"`
	PreflightID   string `json:"preflightId,omitempty"`
	CommitNonce   string `json:"commitNonce,omitempty"`
}

// Validate checks the phase-specific authority evidence.
func (a EffectAuthorityReceipt) Validate() error {
	if !workleasev1.ValidDigest(a.RequestDigest) {
		return workleasev1.ErrInvalid
	}
	switch a.Phase {
	case "prepare":
		if a.CommitNonce == "" && ((a.Outcome == "prepared" && workleasev1.ValidIDs(a.PreflightID)) ||
			(a.Outcome == "denied" && a.PreflightID == "")) {
			return nil
		}
	case "commit":
		if a.PreflightID == "" && workleasev1.ValidIDs(a.CommitNonce) &&
			(a.Outcome == "authorized_hold" || a.Outcome == "input_basis_stale" || a.Outcome == "denied") {
			return nil
		}
	}
	return workleasev1.ErrInvalid
}

// Matches reports whether this intermediate receipt answers the exact phase.
func (a EffectAuthorityReceipt) Matches(r EffectAuthorityRequest) bool {
	digest, err := workleasev1.DigestOf(r)
	return err == nil && wire.CheckVersion(a.V) == nil && wire.CheckVersion(r.V) == nil &&
		a.Validate() == nil && r.Validate() == nil && a.Phase == r.Phase && a.CommitNonce == r.CommitNonce &&
		a.RequestDigest == digest
}

// CommitPreparation is the exact Core proof checked by the final Messenger CAS.
type CommitPreparation struct {
	wire.Header
	Provenance     EffectProvenance      `json:"provenance"`
	Scope          workleasev1.WorkScope `json:"scope"`
	EffectGrantID  string                `json:"effectGrantId"`
	CommitNonce    string                `json:"commitNonce"`
	ThroughWorkSeq int64                 `json:"throughWorkSeq"`
	RequestDigest  string                `json:"requestDigest"`
	// ThroughMessengerPosition is the last contiguous owner input checked by the hold.
	ThroughMessengerPosition int64 `json:"throughMessengerPosition,omitempty"`
}

// Validate requires the committed input boundary and exact grant and nonce.
func (p CommitPreparation) Validate() error {
	if !p.Provenance.Valid() || !p.Scope.Valid() || !workleasev1.ValidIDs(p.EffectGrantID, p.CommitNonce) ||
		p.ThroughWorkSeq < 1 || p.ThroughMessengerPosition < 0 || !workleasev1.ValidDigest(p.RequestDigest) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// Matches reports whether Core prepared precisely this Work COMMIT.
func (p CommitPreparation) Matches(r EffectAuthorityRequest) bool {
	digest, err := workleasev1.DigestOf(r)
	return err == nil && p.Validate() == nil && r.Validate() == nil && wire.CheckVersion(p.V) == nil && wire.CheckVersion(r.V) == nil &&
		r.Phase == "commit" && p.Provenance == r.Provenance && p.Scope == r.Binding.Basis.Scope &&
		p.EffectGrantID == r.EffectGrantID && p.CommitNonce == r.CommitNonce &&
		p.ThroughWorkSeq == r.Binding.Basis.ThroughWorkSeq && p.RequestDigest == digest &&
		(p.ThroughMessengerPosition == 0 || p.ThroughMessengerPosition == r.Binding.Basis.ThroughMessengerPosition)
}

// EffectCommitRequest carries a committed Core preparation in a machine
// assertion from Core. Messenger verifies that it matches the durable hold
// before making or replaying the final decision for the same grant and nonce.
type EffectCommitRequest struct {
	wire.Header
	Preparation CommitPreparation `json:"preparation"`
}

// Validate checks the exact preparation carried by this request.
func (r EffectCommitRequest) Validate() error {
	if err := wire.CheckVersion(r.V); err != nil {
		return err
	}
	if err := wire.CheckVersion(r.Preparation.V); err != nil {
		return err
	}
	if r.Preparation.ThroughMessengerPosition < 1 {
		return workleasev1.ErrInvalid
	}
	return r.Preparation.Validate()
}

// EffectCommitReceipt is the final durable grant decision, including refusals.
type EffectCommitReceipt struct {
	wire.Header
	Preparation              CommitPreparation `json:"preparation"`
	ThroughMessengerPosition int64             `json:"throughMessengerPosition"`
	Outcome                  string            `json:"outcome"`
	ProofDigest              string            `json:"proofDigest"`
}

// Validate verifies the prepared or closed proof and typed grant outcome.
func (r EffectCommitReceipt) Validate() error {
	if wire.CheckVersion(r.Preparation.V) != nil || r.Preparation.Validate() != nil ||
		r.ThroughMessengerPosition < 1 || !workleasev1.ValidDigest(r.ProofDigest) {
		return workleasev1.ErrInvalid
	}
	if r.Preparation.ThroughMessengerPosition > 0 {
		digest, err := r.DecisionDigest()
		if err != nil || r.ThroughMessengerPosition != r.Preparation.ThroughMessengerPosition || r.ProofDigest != digest {
			return workleasev1.ErrInvalid
		}
	}
	switch r.Outcome {
	case "released", "input_basis_stale", "grant_never_released":
		return nil
	}
	return workleasev1.ErrInvalid
}

// DecisionDigest binds both accepted boundaries, the grant and nonce, and
// the committed Messenger outcome. The authenticated receiver supplies it.
func (r EffectCommitReceipt) DecisionDigest() (string, error) {
	r.ProofDigest = ""
	return workleasev1.DigestOf(r)
}

// Matches reports whether the final receipt closes this precise preparation.
func (r EffectCommitReceipt) Matches(p CommitPreparation) bool {
	return wire.CheckVersion(r.V) == nil && r.Validate() == nil && r.Preparation == p
}

// MatchesRequest reports whether the receipt answers this exact final COMMIT.
// Both a release and a committed refusal resolve the preparation.
func (r EffectCommitReceipt) MatchesRequest(req EffectCommitRequest) bool {
	return req.Validate() == nil && r.Matches(req.Preparation)
}

// ConfirmationKey identifies a single server question across calls and tabs.
type ConfirmationKey struct {
	OwnerID        string `json:"ownerId"`
	WorkID         string `json:"workId"`
	RootItemID     string `json:"rootItemId"`
	EffectKind     string `json:"effectKind"`
	AuthorizedSlot string `json:"authorizedSlot"`
}

func (k ConfirmationKey) valid() bool {
	return workleasev1.ValidIDs(k.OwnerID, k.WorkID, k.RootItemID, k.EffectKind, k.AuthorizedSlot)
}

// EffectConfirmation is a frozen question revision of purpose work_effect_confirm.
type EffectConfirmation struct {
	wire.Header
	Key                  ConfirmationKey `json:"confirmationKey"`
	ConfirmationRevision int64           `json:"confirmationRevision"`
	QuestionID           string          `json:"questionId"`
	Purpose              string          `json:"purpose"`
	EffectDigest         string          `json:"effectDigest"`
	InputSetDigest       string          `json:"inputSetDigest"`
}

// Validate checks one server-created question revision and effect identity.
func (r EffectConfirmation) Validate() error {
	if !r.Key.valid() || r.ConfirmationRevision < 1 || !workleasev1.ValidIDs(r.QuestionID) ||
		r.Purpose != "work_effect_confirm" || !workleasev1.ValidDigest(r.EffectDigest) || !workleasev1.ValidDigest(r.InputSetDigest) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// EffectConfirmationAnswer binds the actor to an option of one server question.
type EffectConfirmationAnswer struct {
	EffectConfirmation
	ActorID  string `json:"actorId"`
	OptionID string `json:"optionId"`
}

// Validate checks owner and option identity before the server-side CAS.
func (r EffectConfirmationAnswer) Validate() error {
	if !workleasev1.ValidIDs(r.ActorID, r.OptionID) || r.ActorID != r.Key.OwnerID {
		return workleasev1.ErrInvalid
	}
	return r.EffectConfirmation.Validate()
}

// EffectConfirmationDecision reports the unique decision for one revision.
type EffectConfirmationDecision struct {
	EffectConfirmation
	DecisionID string `json:"decisionId"`
	OptionID   string `json:"optionId"`
	Outcome    string `json:"outcome"`
}

// Validate requires a known result and the exact durable decision identity.
func (r EffectConfirmationDecision) Validate() error {
	if !workleasev1.ValidIDs(r.DecisionID, r.OptionID) || (r.Outcome != "confirmed" && r.Outcome != "declined") {
		return workleasev1.ErrInvalid
	}
	return r.EffectConfirmation.Validate()
}
