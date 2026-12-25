package workconvv1

import (
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// AssistantActRouteClass scopes the machine assertion of the representative action relay, which Orchestrator sends to Messenger
// (IMPL-083 phase 4 L6).
const AssistantActRouteClass = "work-assistant-act"

const (
	// AssistantRelayRender asks for the canonical message of one visible reply and the publication it is staged under.
	AssistantRelayRender = "render"
	// AssistantRelayPreview asks for the receipt of a message the work core already holds, for the action that named it.
	AssistantRelayPreview = "preview"
	// AssistantRelayExpression applies an expression action, a reaction, in the conversation and returns its receipt (IMPL-083 phase 4 R1).
	AssistantRelayExpression = "expression"
)

const (
	// AssistantRelayOK answers a request with the result it asked for.
	AssistantRelayOK = "ok"
	// AssistantRelayForbidden reports a scope, binding or context refusal.
	AssistantRelayForbidden = "forbidden"
	// AssistantRelayUnavailable reports a missing conversation, binding or relay state.
	AssistantRelayUnavailable = "unavailable"
	// AssistantRelayInvalid reports a request that does not fit its contract.
	AssistantRelayInvalid = "invalid"
	// AssistantRelayConflict reports a preview of the same action with another body.
	AssistantRelayConflict = "conflict"
)

// AssistantRelayRequest is Orchestrator's relay of one representative action to Messenger. The action carries the scope, participant,
// context and input set that Workcore froze. For a render Workcore also names the text and question identities; Messenger uses them and
// never computes them.
type AssistantRelayRequest struct {
	wire.Header
	Op         string                `json:"op"`
	Act        ActRequest            `json:"act"`
	Kind       WorkTextKind          `json:"kind,omitempty"`
	Text       string                `json:"text,omitempty"`
	Affect     *RenderAffect         `json:"affect,omitempty"`
	TextID     string                `json:"textId,omitempty"`
	QuestionID string                `json:"questionId,omitempty"`
	Message    *VisibleWorkMessageV1 `json:"message,omitempty"`
}

// Validate checks the contract version, the action and the bounded fields of the named operation.
func (r AssistantRelayRequest) Validate() error {
	if wire.CheckVersion(r.V) != nil || r.Act.Validate() != nil {
		return workleasev1.ErrInvalid
	}
	switch r.Op {
	case AssistantRelayRender:
		return r.validateRender()
	case AssistantRelayPreview:
		return r.validatePreview()
	case AssistantRelayExpression:
		if r.Act.Tool != "react" || r.Message != nil || r.Kind != "" || r.Text != "" || r.Affect != nil || r.TextID != "" || r.QuestionID != "" {
			return workleasev1.ErrInvalid
		}
		return nil
	}
	return workleasev1.ErrInvalid
}

func (r AssistantRelayRequest) validateRender() error {
	if r.Message != nil || !renderText(r.Text) || !workleasev1.ValidIDs(r.TextID) {
		return workleasev1.ErrInvalid
	}
	switch r.Kind {
	case WorkFinal:
		if r.Affect == nil || !validRelayAffect(*r.Affect) || r.QuestionID != "" {
			return workleasev1.ErrInvalid
		}
	case WorkQuestion:
		if r.Affect != nil || !workleasev1.ValidIDs(r.QuestionID) {
			return workleasev1.ErrInvalid
		}
	default:
		return workleasev1.ErrInvalid
	}
	return nil
}

func (r AssistantRelayRequest) validatePreview() error {
	if r.Act.Tool != "preview" || r.Message == nil || r.Kind != "" || r.Text != "" || r.Affect != nil || r.TextID != "" || r.QuestionID != "" {
		return workleasev1.ErrInvalid
	}
	if _, err := r.Message.RenderDigest(); err != nil {
		return workleasev1.ErrInvalid
	}
	return nil
}

// validRelayAffect checks an affect/v1 of a final reply, with the bounds the message itself applies.
func validRelayAffect(a RenderAffect) bool {
	return a.Version == "affect/v1" && a.Intensity >= 0 && a.Intensity <= 3 && validAffect(a.Emotion)
}

// AssistantRelayResponse answers one relay request. An ok answer carries the result of its operation; any other outcome carries nothing.
type AssistantRelayResponse struct {
	wire.Header
	Op          string                `json:"op"`
	Outcome     string                `json:"outcome"`
	Message     *VisibleWorkMessageV1 `json:"message,omitempty"`
	Publication *PublicationScope     `json:"publication,omitempty"`
	Receipt     *PreviewReceipt       `json:"receipt,omitempty"`
	// Act is the receipt of an expression action: what the conversation did with it.
	Act *ActReceipt `json:"actReceipt,omitempty"`
}

// Validate checks the answer's shape: an ok answer has exactly the result of its operation, and no other outcome has any result.
func (a AssistantRelayResponse) Validate() error {
	if wire.CheckVersion(a.V) != nil || (a.Op != AssistantRelayRender && a.Op != AssistantRelayPreview && a.Op != AssistantRelayExpression) ||
		!validRelayOutcome(a.Outcome) {
		return workleasev1.ErrInvalid
	}
	if a.Outcome != AssistantRelayOK {
		if a.Message != nil || a.Publication != nil || a.Receipt != nil || a.Act != nil {
			return workleasev1.ErrInvalid
		}
		return nil
	}
	if (a.Op == AssistantRelayExpression) != (a.Act != nil) {
		return workleasev1.ErrInvalid
	}
	switch a.Op {
	case AssistantRelayExpression:
		if a.Message != nil || a.Publication != nil || a.Receipt != nil || a.Act.Validate() != nil {
			return workleasev1.ErrInvalid
		}
	case AssistantRelayRender:
		if a.Message == nil || a.Publication == nil || a.Receipt != nil || !a.Publication.Valid() {
			return workleasev1.ErrInvalid
		}
		if _, err := a.Message.RenderDigest(); err != nil {
			return workleasev1.ErrInvalid
		}
	case AssistantRelayPreview:
		if a.Receipt == nil || a.Message != nil || a.Publication != nil || !validPreviewReceipt(*a.Receipt) {
			return workleasev1.ErrInvalid
		}
	}
	return nil
}

// Matches reports whether the answer is for this exact request. An ok answer must carry the identities the request named: a render the
// scope, the input set, the text and question identities and the affect; a preview the receipt of the message it presented. A refusal
// claims nothing and matches its operation only.
func (a AssistantRelayResponse) Matches(req AssistantRelayRequest) bool {
	if a.Validate() != nil || req.Validate() != nil || a.Op != req.Op {
		return false
	}
	if a.Outcome != AssistantRelayOK {
		return true
	}
	switch req.Op {
	case AssistantRelayRender:
		return a.matchesRender(req)
	case AssistantRelayPreview:
		return a.matchesPreview(req)
	case AssistantRelayExpression:
		return a.Act.Matches(req.Act)
	}
	return false
}

func (a AssistantRelayResponse) matchesRender(req AssistantRelayRequest) bool {
	m, pub, act := *a.Message, *a.Publication, req.Act
	want, errWant := workleasev1.DigestOf(act.InputSet)
	got, errGot := workleasev1.DigestOf(m.InputSet)
	return errWant == nil && errGot == nil && want == got &&
		m.WorkID == act.Scope.WorkID && m.ConversationID == act.Scope.ConversationID && m.ItemID == act.ItemID &&
		m.TextID == req.TextID && m.Kind == req.Kind && m.QuestionID == req.QuestionID && sameRelayAffect(m.Affect, req.Affect) &&
		pub.WorkID == act.Scope.WorkID && pub.ContainerID == act.Scope.ContainerID && pub.ConversationID == act.Scope.ConversationID
}

func (a AssistantRelayResponse) matchesPreview(req AssistantRelayRequest) bool {
	p, m, act := *a.Receipt, *req.Message, req.Act
	digest, err := m.RenderDigest()
	return err == nil && p.ActionKey == act.InputSet.ActionKey && p.InputSetRevision == act.InputSet.InputSetRevision &&
		p.InputSetDigest == act.InputSet.Digest && p.RenderDigest == digest && p.Matches(m)
}

// sameRelayAffect reports whether two affects are equal, both absent included.
func sameRelayAffect(a, b *RenderAffect) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// validPreviewReceipt checks a receipt whose digest covers its policy and display binding.
func validPreviewReceipt(p PreviewReceipt) bool {
	policy, err := p.PolicyDigest()
	return err == nil && workleasev1.ValidIDs(p.Token, p.PolicyVersion) && p.ActionKey.Valid() && p.InputSetRevision >= 1 &&
		workleasev1.ValidDigest(p.InputSetDigest) && workleasev1.ValidDigest(p.RenderDigest) && p.RightGeneration >= 1 &&
		p.WriterGeneration >= 1 && p.Digest == policy
}

func validRelayOutcome(outcome string) bool {
	switch outcome {
	case AssistantRelayOK, AssistantRelayForbidden, AssistantRelayUnavailable, AssistantRelayInvalid, AssistantRelayConflict:
		return true
	}
	return false
}
