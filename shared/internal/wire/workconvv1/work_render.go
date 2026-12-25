package workconvv1

import (
	"encoding/json"
	"encoding/json/jsontext"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

// WorkTextKind selects the published representation and visibility rules. The type lives in workbridgev1 (IMPL-083 phase 4 P3).
type WorkTextKind = workbridgev1.WorkTextKind

const (
	// WorkFinal is a final message of the representative.
	WorkFinal = workbridgev1.WorkFinal
	// WorkProgress is one ordinary progress message.
	WorkProgress = workbridgev1.WorkProgress
	// WorkQuestion is an input request to the owner.
	WorkQuestion = workbridgev1.WorkQuestion
	// WorkForm is a question with a structured form.
	WorkForm = workbridgev1.WorkForm
	// WorkNotice is a finding published by an assignment cycle.
	WorkNotice = workbridgev1.WorkNotice
)

// RenderAuthor names an actor and the actual label rendered to the reader.
type RenderAuthor struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// RenderAffect is the affect/v1 representation embedded in a visible reply.
type RenderAffect struct {
	Version   string `json:"version"`
	Intensity int    `json:"intensity"`
	Emotion   string `json:"emotion"`
}

// RenderOption fixes the ordered reply options known to the reader.
type RenderOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// RenderFact captures a referenced entity whose revision affected rendering.
type RenderFact struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
}

// VisibleWorkMessageV1 is the checked representation on both existing Work
// surfaces. Ordered lists, labels, watch and schema are part of its digest.
type VisibleWorkMessageV1 struct {
	WorkID           string                      `json:"workId"`
	ConversationID   string                      `json:"conversationId"`
	ItemID           string                      `json:"itemId"`
	InputSet         workleasev1.InputSetReceipt `json:"inputSet"`
	ParentID         string                      `json:"parentId,omitempty"`
	QuotedMessageID  string                      `json:"quotedMessageId,omitempty"`
	QuestionID       string                      `json:"questionId,omitempty"`
	Author           RenderAuthor                `json:"author"`
	Representative   RenderAuthor                `json:"representative"`
	Audience         []string                    `json:"audience"`
	TextID           string                      `json:"textId"`
	Kind             WorkTextKind                `json:"kind"`
	Thread           string                      `json:"thread"`
	Conversation     string                      `json:"conversation"`
	Affect           *RenderAffect               `json:"affect,omitempty"`
	AttachmentIDs    []string                    `json:"attachmentIds"`
	Facts            []RenderFact                `json:"facts"`
	Options          []RenderOption              `json:"options"`
	FormSchema       json.RawMessage             `json:"formSchema,omitempty"`
	FormFields       json.RawMessage             `json:"formFields,omitempty"`
	NotifyOnReaction bool                        `json:"notifyOnReaction"`
}

// RenderDigest computes the canonical digest of both rendered projections.
func (m VisibleWorkMessageV1) RenderDigest() (string, error) {
	if !m.valid() {
		return "", workleasev1.ErrInvalid
	}
	if m.Kind == WorkForm {
		schema, err := canonicalForm(m.FormSchema)
		if err != nil {
			return "", err
		}
		fields, err := canonicalForm(m.FormFields)
		if err != nil {
			return "", err
		}
		m.FormSchema, m.FormFields = schema, fields
	}
	return workleasev1.DigestOf(m)
}

func (m VisibleWorkMessageV1) valid() bool {
	if !workleasev1.ValidIDs(m.WorkID, m.ConversationID, m.ItemID, m.TextID, m.Author.ID, m.Representative.ID) ||
		!renderText(m.Author.Label) || !renderText(m.Representative.Label) || !m.InputSet.Valid() ||
		m.InputSet.ActionKey.WorkID != m.WorkID || !m.Kind.Valid() || !renderText(m.Thread) || !renderText(m.Conversation) ||
		len(m.Audience) == 0 || !boundedIDs(m.Audience) || !boundedIDs(m.AttachmentIDs) ||
		len(m.Facts) > workleasev1.MaxBatch || len(m.Options) > workleasev1.MaxBatch {
		return false
	}
	for _, ref := range []string{m.ParentID, m.QuotedMessageID, m.QuestionID} {
		if ref != "" && !workleasev1.ValidIDs(ref) {
			return false
		}
	}
	for _, f := range m.Facts {
		if !workleasev1.ValidIDs(f.ID) || f.Revision < 1 {
			return false
		}
	}
	for _, o := range m.Options {
		if !workleasev1.ValidIDs(o.ID) || !renderText(o.Label) {
			return false
		}
	}
	if m.Kind == WorkFinal && m.Affect == nil {
		return false
	}
	if m.Affect != nil && (m.Affect.Version != "affect/v1" || m.Affect.Intensity < 0 || m.Affect.Intensity > 3 ||
		!validAffect(m.Affect.Emotion)) {
		return false
	}
	if m.Kind == WorkForm {
		return len(m.FormSchema) > 0 && len(m.FormFields) > 0 && m.QuestionID != ""
	}
	return len(m.FormSchema) == 0 && len(m.FormFields) == 0 && (m.Kind != WorkQuestion || m.QuestionID != "")
}

func renderText(s string) bool {
	return s != "" && len(s) <= workleasev1.MaxTextBytes && utf8.ValidString(s)
}

func boundedIDs(ids []string) bool {
	if ids == nil || len(ids) > workleasev1.MaxBatch {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !workleasev1.ValidIDs(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func canonicalForm(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) > workleasev1.MaxTextBytes {
		return nil, workleasev1.ErrInvalid
	}
	value := jsontext.Value(raw).Clone()
	if err := value.Canonicalize(); err != nil {
		return nil, workleasev1.ErrInvalid
	}
	return json.RawMessage(value), nil
}

// PreviewReceipt binds the displayed bytes to a frozen input set and policy.
type PreviewReceipt struct {
	Token            string                `json:"token"`
	ActionKey        workleasev1.ActionKey `json:"actionKey"`
	InputSetRevision int64                 `json:"inputSetRevision"`
	InputSetDigest   string                `json:"inputSetDigest"`
	RenderDigest     string                `json:"renderDigest"`
	PolicyVersion    string                `json:"policyVersion"`
	RightGeneration  int64                 `json:"rightGeneration"`
	WriterGeneration int64                 `json:"writerGeneration"`
	Digest           string                `json:"digest"`
}

// PolicyDigest returns the digest over the preview's policy and display binding.
func (p PreviewReceipt) PolicyDigest() (string, error) {
	p.Digest = ""
	return workleasev1.DigestOf(p)
}

// Matches reports whether preview still covers the exact visible payload and set.
func (p PreviewReceipt) Matches(m VisibleWorkMessageV1) bool {
	digest, err := m.RenderDigest()
	if err != nil || !workleasev1.ValidIDs(p.Token, p.PolicyVersion) || !p.ActionKey.Valid() ||
		p.ActionKey.WorkID != m.WorkID || p.ActionKey.ExecutionRequestID != m.InputSet.ActionKey.ExecutionRequestID ||
		p.ActionKey.NativeTurnID != m.InputSet.ActionKey.NativeTurnID || p.InputSetRevision != m.InputSet.InputSetRevision ||
		p.InputSetDigest != m.InputSet.Digest || p.RenderDigest != digest || p.RightGeneration < 1 || p.WriterGeneration < 1 {
		return false
	}
	policy, err := p.PolicyDigest()
	return err == nil && p.Digest == policy
}

func validAffect(emotion string) bool {
	// D-188 affect/v1, kept in sync with conversation.AffectEmotions.
	switch emotion {
	case "neutral", "warm", "glad", "amused", "proud", "concerned", "sympathetic", "apologetic",
		"firm", "annoyed", "sad", "curious", "excited":
		return true
	}
	return false
}
