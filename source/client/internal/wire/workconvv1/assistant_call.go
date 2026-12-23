package workconvv1

import (
	"encoding/json"
	"encoding/json/jsontext"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// ActCall is the compact request of one representative action the host forwards to the work core (IMPL-083 phase 4 L6). The host names the
// native turn, the call and its tool; the work core completes the full ActRequest from the journal of the attempt, so the host never
// supplies the scope, the participant, the context or the input set.
type ActCall struct {
	wire.Header
	ExecutionRequestID string          `json:"executionRequestId"`
	NativeTurnID       string          `json:"nativeTurnId"`
	CallID             string          `json:"callId"`
	Tool               string          `json:"tool"`
	Arguments          json.RawMessage `json:"arguments"`
	Preview            *PreviewReceipt `json:"previewReceipt,omitempty"`
	Reaction           *ReactionKey    `json:"reaction,omitempty"`
	ActionVersion      int             `json:"actionVersion,omitempty"`
}

// Validate checks the identity of the call and its bounded arguments, with the bounds ActRequest.Validate applies to the same fields.
func (c ActCall) Validate() error {
	if wire.CheckVersion(c.V) != nil || !workleasev1.ValidIDs(c.ExecutionRequestID, c.NativeTurnID, c.CallID, c.Tool) ||
		(c.ActionVersion != 0 && c.ActionVersion != AssistantActionVersion) || len(c.Arguments) > workleasev1.MaxTextBytes {
		return workleasev1.ErrInvalid
	}
	raw := jsontext.Value(c.Arguments)
	if raw.Kind() != '{' || !raw.IsValid() || (c.Reaction != nil && !c.Reaction.Valid()) {
		return workleasev1.ErrInvalid
	}
	if c.Preview != nil && !c.Preview.ActionKey.Valid() {
		return workleasev1.ErrInvalid
	}
	return nil
}

// MatchesCall reports whether the receipt answers this exact call: its action identity, its tool version and the preview it carries
// only for a preview call. The host checks the receipt of every call with it, because it cannot rebuild the digest of the full request.
func (a ActReceipt) MatchesCall(c ActCall) bool {
	return wire.CheckVersion(a.V) == nil && a.Validate() == nil && a.ActionKey.ExecutionRequestID == c.ExecutionRequestID &&
		a.ActionKey.NativeTurnID == c.NativeTurnID && a.ActionKey.CallID == c.CallID && a.ActionVersion == c.ActionVersion &&
		(a.Preview == nil || c.Tool == "preview") && a.matchesGitHub(c.Tool)
}
