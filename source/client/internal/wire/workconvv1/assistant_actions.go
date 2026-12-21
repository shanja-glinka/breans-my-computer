package workconvv1

import (
	"encoding/json"
	"encoding/json/jsontext"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

const (
	// AssistantActionsProtocol names assistant action provenance on Work turns.
	AssistantActionsProtocol = "assistant_actions_v1"
	// AssistantActionVersion adds the successful preview receipt to action replies.
	AssistantActionVersion = 2
	// AssistantActPath is the authorized Orchestrator-to-Messenger action route.
	AssistantActPath = wire.MachinePathPrefix + "work-assistant:act"
	// HostAssistantActPathFormat is the personal host action relay.
	HostAssistantActPathFormat = wire.MachinePathPrefix + "hosts/%s/work-assistant:act"
)

// ReactionKey is the single causal key shared by watch and informational steer.
type ReactionKey struct {
	MessageID             string `json:"messageId"`
	HumanActor            string `json:"humanActor"`
	ReactionGeneration    int64  `json:"reactionGeneration"`
	ReactionPolicyVersion int64  `json:"reactionPolicyVersion"`
}

// Valid checks the committed causal identity.
func (k ReactionKey) Valid() bool {
	return workleasev1.ValidIDs(k.MessageID, k.HumanActor) && k.ReactionGeneration > 0 && k.ReactionPolicyVersion > 0
}

// ActRequest carries a scoped native action and its saved input set.
type ActRequest struct {
	wire.Header
	Scope         workleasev1.WorkScope       `json:"scope"`
	AgentID       string                      `json:"agentId"`
	ItemID        string                      `json:"itemId"`
	ContextClass  workleasev1.ContextClass    `json:"contextClass"`
	MoodEpoch     int64                       `json:"moodEpoch"`
	InputSet      workleasev1.InputSetReceipt `json:"inputSet"`
	StartDigest   string                      `json:"startDigest"`
	Tool          string                      `json:"tool"`
	Arguments     json.RawMessage             `json:"arguments"`
	Reaction      *ReactionKey                `json:"reaction,omitempty"`
	Preview       *PreviewReceipt             `json:"previewReceipt,omitempty"`
	ActionVersion int                         `json:"actionVersion,omitempty"`
}

// Validate checks authority facts and bounded tool-specific arguments.
// The registered tool decoder must then validate its own argument shape.
func (r ActRequest) Validate() error {
	if r.ActionVersion != 0 && r.ActionVersion != AssistantActionVersion {
		return workleasev1.ErrInvalid
	}
	if !r.Scope.Valid() || !workleasev1.ValidIDs(r.AgentID, r.ItemID, r.Tool) || r.MoodEpoch < 0 ||
		!r.InputSet.Valid() || r.InputSet.ActionKey.WorkID != r.Scope.WorkID || r.InputSet.Inputs[0].OwnerID != r.Scope.OwnerID ||
		!workleasev1.ValidDigest(r.StartDigest) || len(r.Arguments) > workleasev1.MaxTextBytes {
		return workleasev1.ErrInvalid
	}
	raw := jsontext.Value(r.Arguments)
	if raw.Kind() != '{' || !raw.IsValid() || (r.Reaction != nil && !r.Reaction.Valid()) {
		return workleasev1.ErrInvalid
	}
	switch r.ContextClass {
	case workleasev1.ReactionOnly:
		origin := r.InputSet.Inputs[0]
		if r.Reaction == nil || origin.SourceKind != workleasev1.ReactionWake ||
			r.Reaction.MessageID != origin.SourceMessageID || r.Reaction.HumanActor != origin.OriginalAuthor {
			return workleasev1.ErrInvalid
		}
	case workleasev1.OwnerDialogue, workleasev1.ScheduledAssignment, workleasev1.Service:
		for _, input := range r.InputSet.Inputs {
			if input.SourceKind == workleasev1.ReactionWake {
				return workleasev1.ErrInvalid
			}
		}
	default:
		return workleasev1.ErrInvalid
	}
	return nil
}

// ReactionToolAllowed reports whether the manifest permits this reaction-only
// action. Other contexts still require their own tool and authority rules.
func (r ActRequest) ReactionToolAllowed() bool {
	if r.Validate() != nil {
		return false
	}
	if r.ContextClass != workleasev1.ReactionOnly {
		return true
	}
	switch r.Tool {
	case "read_context", "preview", "react", "silent":
		return true
	case "say":
		var say struct {
			Kind      string `json:"kind"`
			Text      string `json:"text"`
			Emotion   string `json:"emotion"`
			Intensity int    `json:"intensity"`
		}
		return workleasev1.StrictJSON(r.Arguments, &say) == nil && say.Kind == "final" &&
			renderText(say.Text) && validAffect(say.Emotion) && say.Intensity >= 0 && say.Intensity <= 3
	}
	return false
}

// ActReceipt is the exact applied or denied result of a broker action.
type ActReceipt struct {
	wire.Header
	ActionKey        workleasev1.ActionKey          `json:"actionKey"`
	InputSetRevision int64                          `json:"inputSetRevision"`
	InputSetDigest   string                         `json:"inputSetDigest"`
	RequestDigest    string                         `json:"requestDigest"`
	Outcome          string                         `json:"outcome"`
	Reason           string                         `json:"reason,omitempty"`
	ActionVersion    int                            `json:"actionVersion,omitempty"`
	Preview          *PreviewReceipt                `json:"previewReceipt,omitempty"`
	Confirmation     *EffectConfirmation            `json:"confirmation,omitempty"`
	GitHub           *workbridgev1.GitHubToolOutput `json:"github,omitempty"`
}

// Validate checks a typed outcome for a frozen action input set.
func (a ActReceipt) Validate() error {
	if !a.ActionKey.Valid() || a.InputSetRevision < 1 || !workleasev1.ValidDigest(a.InputSetDigest) ||
		!workleasev1.ValidDigest(a.RequestDigest) {
		return workleasev1.ErrInvalid
	}
	if a.ActionVersion != 0 && a.ActionVersion != AssistantActionVersion {
		return workleasev1.ErrInvalid
	}
	if a.GitHub != nil && (a.Outcome != "applied" || len(a.GitHub.Text) > workbridgev1.MaxGitHubToolOutputBytes ||
		a.Preview != nil || a.Confirmation != nil) {
		return workleasev1.ErrInvalid
	}
	if a.Confirmation != nil {
		q := a.Confirmation
		if a.ActionVersion != AssistantActionVersion || a.Outcome != "confirmation_required" ||
			wire.CheckVersion(q.V) != nil || q.Validate() != nil || q.Key.WorkID != a.ActionKey.WorkID ||
			q.InputSetDigest != a.InputSetDigest {
			return workleasev1.ErrInvalid
		}
	} else if a.ActionVersion == AssistantActionVersion && a.Outcome == "confirmation_required" {
		return workleasev1.ErrInvalid
	}
	if p := a.Preview; p != nil {
		digest, err := p.PolicyDigest()
		if a.ActionVersion != AssistantActionVersion || a.Outcome != "applied" ||
			p.ActionKey != a.ActionKey || p.InputSetRevision != a.InputSetRevision || p.InputSetDigest != a.InputSetDigest ||
			!workleasev1.ValidIDs(p.Token, p.PolicyVersion) || !workleasev1.ValidDigest(p.RenderDigest) ||
			p.RightGeneration < 1 || p.WriterGeneration < 1 || err != nil || p.Digest != digest {
			return workleasev1.ErrInvalid
		}
	}
	switch a.Outcome {
	case "applied":
		if a.Reason == "" {
			return nil
		}
	case "denied", "input_not_settled", "input_revision_changed", "preview_mismatch", "stale", "confirmation_required":
		if workleasev1.ValidIDs(a.Reason) {
			return nil
		}
	}
	return workleasev1.ErrInvalid
}

// Matches reports whether the receipt is for this exact action and arguments.
func (a ActReceipt) Matches(r ActRequest) bool {
	if a.Confirmation != nil && a.Confirmation.Key.OwnerID != r.Scope.OwnerID {
		return false
	}
	if a.ActionVersion != r.ActionVersion || !a.matchesGitHub(r.Tool) || (a.Preview != nil && r.Tool != "preview") ||
		(r.ActionVersion == AssistantActionVersion && r.Tool == "preview" && a.Outcome == "applied" && a.Preview == nil) {
		return false
	}
	digest, err := workleasev1.DigestOf(r)
	return err == nil && a.Validate() == nil && r.Validate() == nil && wire.CheckVersion(a.V) == nil && wire.CheckVersion(r.V) == nil &&
		a.ActionKey == r.InputSet.ActionKey && a.InputSetRevision == r.InputSet.InputSetRevision &&
		a.InputSetDigest == r.InputSet.Digest && a.RequestDigest == digest
}

func (a ActReceipt) matchesGitHub(tool string) bool {
	return (a.GitHub != nil) == (tool == workbridgev1.GitHubToolName && a.Outcome == "applied")
}
