package workbridgev1

import (
	"encoding/json"
	"encoding/json/jsontext"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// WorkInputsProtocol names the generation-aware intake and gap protocol.
const WorkInputsProtocol = "work_inputs"

const (
	// WorkCommandVersion adds typed delivery and acknowledgement to the existing channel.
	WorkCommandVersion = 4
	// WorkInputGapOp identifies a gap tombstone sent on the command channel.
	WorkInputGapOp = "work_input_gap"
	// WorkPublicationRejectedOp identifies a rejected publication sent outside WorkSeq.
	WorkPublicationRejectedOp = "work_publication_rejected"
	// WorkPublicationVisibleOp identifies a visible publication sent outside WorkSeq (IMPL-083 phase 4 P3).
	WorkPublicationVisibleOp = "work_publication_visible"
)

// GapReason says how a committed WorkSeq was closed without delivery.
type GapReason string

const (
	// GapRevoked records revocation of the reserved input.
	GapRevoked GapReason = "revoked"
	// GapExpired records an explicit committed closure at expiry.
	GapExpired GapReason = "expired"
	// GapNotHandedOut records a closed producer that never handed out the input.
	GapNotHandedOut GapReason = "not_handed_out"
)

// InputGap is durable closure evidence for a reserved input sequence number.
type InputGap struct {
	Reason      GapReason `json:"reason"`
	OperationID string    `json:"operationId"`
	ProofDigest string    `json:"proofDigest"`
}

// WorkInput carries the next verified command or an exact gap tombstone.
// Command payloads follow the existing Work command contracts.
type WorkInput struct {
	wire.Header
	Scope               workleasev1.WorkScope   `json:"scope"`
	Origin              workleasev1.InputOrigin `json:"origin"`
	ItemID              string                  `json:"itemId,omitempty"`
	QuestionID          string                  `json:"questionId,omitempty"`
	WakeID              string                  `json:"wakeId,omitempty"`
	CommandID           string                  `json:"commandId,omitempty"`
	Digest              string                  `json:"digest"`
	Gap                 *InputGap               `json:"gap,omitempty"`
	WorkContractVersion int                     `json:"workContractVersion,omitempty"`
	DispatchDigest      string                  `json:"dispatchDigest,omitempty"`
}

// InputDigest binds the accepted command or gap to its entire frozen origin.
func (i WorkInput) InputDigest() (string, error) {
	i.Digest = ""
	return workleasev1.DigestOf(i)
}

// Validate checks the scope and the exclusive live or tombstone outcome.
func (i WorkInput) Validate() error {
	if !i.Scope.Valid() || !i.Origin.Valid() || i.Scope.OwnerID != i.Origin.OwnerID ||
		!workleasev1.ValidDigest(i.Digest) {
		return workleasev1.ErrInvalid
	}
	if i.WorkContractVersion != 0 || i.DispatchDigest != "" {
		digest, err := i.InputDigest()
		if i.WorkContractVersion != WorkCommandVersion || !workleasev1.ValidDigest(i.DispatchDigest) ||
			err != nil || digest != i.Digest {
			return workleasev1.ErrInvalid
		}
	}
	if i.Gap != nil {
		if i.CommandID == "" && i.ItemID == "" && i.QuestionID == "" && i.WakeID == "" &&
			workleasev1.ValidIDs(i.Gap.OperationID) && workleasev1.ValidDigest(i.Gap.ProofDigest) {
			switch i.Gap.Reason {
			case GapRevoked, GapExpired, GapNotHandedOut:
				return nil
			}
		}
		return workleasev1.ErrInvalid
	}
	if !workleasev1.ValidIDs(i.CommandID) || (i.ItemID != "" && !workleasev1.ValidIDs(i.ItemID)) ||
		(i.WakeID != "" && !workleasev1.ValidIDs(i.WakeID)) ||
		(i.Origin.SourceKind == workleasev1.LinkedReply && !workleasev1.ValidIDs(i.ItemID, i.QuestionID)) ||
		(i.Origin.SourceKind != workleasev1.LinkedReply && i.QuestionID != "") ||
		(i.Origin.SourceKind == workleasev1.AssignmentWake && !workleasev1.ValidIDs(i.WakeID, i.ItemID)) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// WorkInputAck confirms the exact input and committed Workcore cursor.
type WorkInputAck struct {
	wire.Header
	Scope   workleasev1.WorkScope `json:"scope"`
	InputID string                `json:"inputId"`
	WorkSeq int64                 `json:"workSeq"`
	Digest  string                `json:"digest"`
}

// Validate checks the receiver's committed cursor and input identity.
func (a WorkInputAck) Validate() error {
	if !a.Scope.Valid() || !workleasev1.ValidIDs(a.InputID) || a.WorkSeq < 1 || !workleasev1.ValidDigest(a.Digest) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// Matches reports whether the ACK advances only the offered input.
func (a WorkInputAck) Matches(i WorkInput) bool {
	return i.WorkContractVersion == WorkCommandVersion && wire.CheckVersion(a.V) == nil && wire.CheckVersion(i.V) == nil &&
		a.Validate() == nil && i.Validate() == nil && a.Scope == i.Scope &&
		a.InputID == i.Origin.InputID && a.WorkSeq == i.Origin.WorkSeq && a.Digest == i.Digest
}

// DispatchDigest binds the dispatch command and compact argument bytes.
// The WorkInput separately binds this hash to its accepted origin.
func (c Command) DispatchDigest() (string, error) {
	return workleasev1.DigestOf(struct {
		CommandID string          `json:"commandId"`
		WorkID    string          `json:"workId"`
		Op        string          `json:"op"`
		Args      json.RawMessage `json:"args"`
	}{c.CommandID, c.WorkID, c.Op, c.Args})
}

func (c Command) validateWorkDelivery() error {
	if c.WorkInput == nil && c.PublicationRejection == nil && c.PublicationVisible == nil {
		if c.Op == WorkInputGapOp || c.Op == WorkPublicationRejectedOp || c.Op == WorkPublicationVisibleOp {
			return workleasev1.ErrInvalid
		}
		return nil
	}
	if !workleasev1.ValidIDs(c.CommandID, c.WorkID, c.Op) || !validTypedCommandArgs(c.Args) {
		return workleasev1.ErrInvalid
	}
	if input := c.WorkInput; input != nil {
		if c.PublicationRejection != nil || c.PublicationVisible != nil || c.Op == WorkPublicationRejectedOp || c.Op == WorkPublicationVisibleOp ||
			wire.CheckVersion(input.V) != nil || input.Validate() != nil || input.WorkContractVersion != WorkCommandVersion || input.Scope.WorkID != c.WorkID ||
			(input.Gap == nil && (input.CommandID != c.CommandID || c.Op == WorkInputGapOp)) ||
			(input.Gap != nil && c.Op != WorkInputGapOp) {
			return workleasev1.ErrInvalid
		}
		digest, err := c.DispatchDigest()
		if err != nil || digest != input.DispatchDigest {
			return workleasev1.ErrInvalid
		}
		return nil
	}
	if visible := c.PublicationVisible; visible != nil {
		if c.PublicationRejection != nil || c.Op != WorkPublicationVisibleOp || wire.CheckVersion(visible.V) != nil ||
			visible.Validate() != nil || visible.WorkID != c.WorkID {
			return workleasev1.ErrInvalid
		}
		return nil
	}
	rejection := c.PublicationRejection
	if c.Op != WorkPublicationRejectedOp || wire.CheckVersion(rejection.V) != nil ||
		rejection.Validate() != nil || rejection.WorkID != c.WorkID {
		return workleasev1.ErrInvalid
	}
	return nil
}

func validTypedCommandArgs(args json.RawMessage) bool {
	if len(args) > MaxCommandArgsBytes {
		return false
	}
	var fields map[string]json.RawMessage
	return jsontext.Value(args).IsValid() && json.Unmarshal(args, &fields) == nil && fields != nil
}

// Validate checks the extended poll version while retaining legacy polling.
func (b CommandsBody) Validate() error {
	if b.WorkContractVersion != 0 && b.WorkContractVersion != WorkCommandVersion {
		return workleasev1.ErrInvalid
	}
	if b.Limit < 1 || b.Limit > MaxCommandsPerPoll || b.WaitMS < 0 || b.WaitMS > MaxWaitMS || !ValidStalled(b.Stalled) {
		return workleasev1.ErrInvalid
	}
	return nil
}

// Validate checks a forwarded poll for the strict Work decoder.
func (r CommandsRequest) Validate() error { return r.Body.Validate() }

// Validate checks all typed deliveries and their negotiated version.
func (r CommandsResponse) Validate() error {
	if (r.WorkContractVersion != 0 && r.WorkContractVersion != WorkCommandVersion) ||
		len(r.Commands) > MaxCommandsPerPoll {
		return workleasev1.ErrInvalid
	}
	for _, cmd := range r.Commands {
		if (cmd.WorkInput != nil || cmd.PublicationRejection != nil || cmd.PublicationVisible != nil) && r.WorkContractVersion != WorkCommandVersion {
			return workleasev1.ErrInvalid
		}
		if err := cmd.validateWorkDelivery(); err != nil {
			return err
		}
	}
	return nil
}

// Validate checks the exact typed ACK or the legacy acknowledgement envelope. Exactly one typed receipt may be present.
func (a AckBody) Validate() error {
	if a.WorkContractVersion == 0 && a.InputAck == nil && a.PublicationAck == nil && a.VisibleAck == nil {
		return nil
	}
	if a.WorkContractVersion != WorkCommandVersion || !workleasev1.ValidIDs(a.CommandID, a.WorkID) ||
		(a.Outcome != OutcomeAccepted && a.Outcome != OutcomeAlreadyAccepted) || a.Code != "" || a.Reason != "" {
		return workleasev1.ErrInvalid
	}
	switch {
	case a.InputAck != nil && a.PublicationAck == nil && a.VisibleAck == nil:
		if a.InputAck.Scope.WorkID == a.WorkID && wire.CheckVersion(a.InputAck.V) == nil {
			return a.InputAck.Validate()
		}
	case a.PublicationAck != nil && a.InputAck == nil && a.VisibleAck == nil:
		if a.PublicationAck.WorkID == a.WorkID && wire.CheckVersion(a.PublicationAck.V) == nil {
			return a.PublicationAck.Validate()
		}
	case a.VisibleAck != nil && a.InputAck == nil && a.PublicationAck == nil:
		if a.VisibleAck.WorkID == a.WorkID && wire.CheckVersion(a.VisibleAck.V) == nil {
			return a.VisibleAck.Validate()
		}
	}
	return workleasev1.ErrInvalid
}

// Validate binds a forwarded typed input ACK to the authenticated owner.
func (r AckRequest) Validate() error {
	if a := r.Body.InputAck; a != nil && a.Scope.OwnerID != r.Authority.OwnerID {
		return workleasev1.ErrInvalid
	}
	return r.Body.Validate()
}

// MatchesTypedCommand checks the stored command and typed outcome before advancing WorkSeq or removing a publication from the outbox.
func (a AckBody) MatchesTypedCommand(c Command) bool {
	if a.WorkContractVersion != WorkCommandVersion || a.Validate() != nil || c.validateWorkDelivery() != nil ||
		a.CommandID != c.CommandID || a.WorkID != c.WorkID {
		return false
	}
	if c.WorkInput != nil {
		return a.InputAck != nil && a.InputAck.Matches(*c.WorkInput)
	}
	if c.PublicationVisible != nil {
		return a.VisibleAck != nil && a.VisibleAck.Matches(*c.PublicationVisible)
	}
	return c.PublicationRejection != nil && a.PublicationAck != nil &&
		a.PublicationAck.Matches(*c.PublicationRejection)
}

// MatchesTypedCommand checks the host envelope as well as the typed outcome.
func (a HostAckRequest) MatchesTypedCommand(c Command) bool {
	return wire.CheckVersion(a.V) == nil && a.AckBody.MatchesTypedCommand(c)
}

// MatchesTypedCommand checks the forwarded envelope and exact scoped command.
func (r AckRequest) MatchesTypedCommand(c Command) bool {
	return wire.CheckVersion(r.V) == nil && r.Validate() == nil && r.Body.MatchesTypedCommand(c)
}
