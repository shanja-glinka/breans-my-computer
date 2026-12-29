package thread

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/media"
)

// AuthorKind tells a person from an agent as the author of a message, and
// both from the publisher of an information thread (D-67).
type AuthorKind string

// Kinds of author.
const (
	AuthorHuman AuthorKind = "human"
	AuthorAgent AuthorKind = "agent"
	// AuthorPublisher writes information threads: a display identity
	// written by migrations (the section publisher, a quoted person or
	// agent), never an account that signs in.
	AuthorPublisher AuthorKind = "publisher"
)

// ParseAuthorKind converts a stored string into an AuthorKind and rejects
// unknown values with a validation error.
func ParseAuthorKind(raw string) (AuthorKind, error) {
	switch k := AuthorKind(raw); k {
	case AuthorHuman, AuthorAgent, AuthorPublisher:
		return k, nil
	default:
		return "", newValidationError("authorKind", fmt.Sprintf("unknown value %q", raw))
	}
}

// MessageKind tells the opening request of a thread from a discussion reply.
type MessageKind string

// Kinds of message.
const (
	KindRequest MessageKind = "request"
	KindReply   MessageKind = "reply"
)

// ParseMessageKind converts a stored string into a MessageKind and rejects
// unknown values with a validation error.
func ParseMessageKind(raw string) (MessageKind, error) {
	switch k := MessageKind(raw); k {
	case KindRequest, KindReply:
		return k, nil
	default:
		return "", newValidationError("kind", fmt.Sprintf("unknown value %q", raw))
	}
}

// Message is one entry of a thread. ParentID is empty for a message that
// answers the whole thread. RootID is empty for the request, equals ID for a
// root discussion reply and equals the branch root for a reply shown in the
// second level; ParentID still preserves the exact direct target. CycleID and Round implement the cycle rule of
// CONCEPT-INTERACTION: an accepted human message in a thread with agents
// starts a new cycle and sits in round 0 (CycleID is "" when no agent takes
// part); agent messages carry the cycle and round they answer in and the
// ExecutionID that produced them. ClientRequestID makes sends idempotent
// per author and thread and is empty when the client supplied none.
// AttachmentIDs are the files a person sends with the message (D-44); they
// are a write-side input attached by the repository in the same
// transaction as the message and are not re-read from storage (the read
// model carries the files themselves).
type Message struct {
	ID              string
	ThreadID        string
	AuthorKind      AuthorKind
	AuthorID        string
	ParentID        string
	RootID          string
	Kind            MessageKind
	Text            string
	ClientRequestID string
	CycleID         string
	Round           int
	ExecutionID     string
	DiscussionEpoch int64
	AttachmentIDs   []string
	CreatedAt       time.Time
	Version         int64
	EditedAt        *time.Time
	DeletedAt       *time.Time
	// Position is the dense 1-based position of the message in its thread,
	// assigned by storage at insert and never changed (IMPL-063, D-101 item 2);
	// 0 for a message that is not stored yet.
	Position int64
	// RuntimeResolutionReason is read from the exact persisted Core authority
	// for an accepted agent result, never inferred from the current profile.
	RuntimeResolutionReason string
}

// HumanMessageInput carries what a person sends. ParentID, ClientRequestID,
// CycleID and AttachmentIDs are optional; CycleID is set when the message
// starts a cycle.
type HumanMessageInput struct {
	ID              string
	ThreadID        string
	AuthorID        string
	ParentID        string
	Text            string
	ClientRequestID string
	CycleID         string
	AttachmentIDs   []string
}

// NewHumanMessage creates a message of the given kind written by a person.
// The text is trimmed and must be at most [MaxRequestLength] runes for a
// request or [MaxTextLength] runes for a reply; it may be empty only when
// the message carries at least one attachment (D-44). Identifiers must be
// present; a request never has a parent. Round is always 0: a human message
// opens a cycle, never continues one. The attachment ids are copied as
// given; their count and uniqueness are checked by [media.Limits] in the
// scenario and their ownership by the repository.
func NewHumanMessage(kind MessageKind, in HumanMessageInput, now time.Time) (Message, error) {
	if _, err := ParseMessageKind(string(kind)); err != nil {
		return Message{}, err
	}
	if kind == KindRequest && in.ParentID != "" {
		return Message{}, newValidationError("parentId", "a request has no parent")
	}
	limit := MaxTextLength
	if kind == KindRequest {
		limit = MaxRequestLength
	}
	base, err := newMessage(in.ID, in.ThreadID, in.AuthorID, in.ParentID, in.Text, limit, len(in.AttachmentIDs) > 0, now)
	if err != nil {
		return Message{}, err
	}
	base.AuthorKind = AuthorHuman
	base.Kind = kind
	base.ClientRequestID = strings.TrimSpace(in.ClientRequestID)
	base.CycleID = strings.TrimSpace(in.CycleID)
	if len(in.AttachmentIDs) > 0 {
		base.AttachmentIDs = append([]string(nil), in.AttachmentIDs...)
	}
	return base, nil
}

// AgentMessageInput carries an accepted public reply of an agent: the
// cycle and round it answers in and the execution that produced it.
type AgentMessageInput struct {
	ID          string
	ThreadID    string
	AgentID     string
	ParentID    string
	RootID      string
	Text        string
	CycleID     string
	Round       int
	ExecutionID string
}

// NewAgentMessage creates a reply written by an agent. The text follows
// the same limits as a human message and is never rewritten beyond
// trimming; cycle and execution identifiers are required.
func NewAgentMessage(in AgentMessageInput, now time.Time) (Message, error) {
	for field, value := range map[string]string{"cycleId": in.CycleID, "executionId": in.ExecutionID} {
		if strings.TrimSpace(value) == "" {
			return Message{}, newValidationError(field, "must not be empty")
		}
	}
	if in.Round < 0 {
		return Message{}, newValidationError("round", "must not be negative")
	}
	base, err := newMessage(in.ID, in.ThreadID, in.AgentID, in.ParentID, in.Text, MaxTextLength, false, now)
	if err != nil {
		return Message{}, err
	}
	base.AuthorKind = AuthorAgent
	base.Kind = KindReply
	base.RootID = strings.TrimSpace(in.RootID)
	base.CycleID = in.CycleID
	base.Round = in.Round
	base.ExecutionID = in.ExecutionID
	return base, nil
}

// newMessage validates the fields every message shares; limit bounds the
// text in runes and allowEmpty permits a blank text (a message that carries
// attachments).
func newMessage(id, threadID, authorID, parentID, text string, limit int, allowEmpty bool, now time.Time) (Message, error) {
	for field, value := range map[string]string{"id": id, "threadId": threadID, "authorId": authorID} {
		if strings.TrimSpace(value) == "" {
			return Message{}, newValidationError(field, "must not be empty")
		}
	}
	text = strings.TrimSpace(text)
	if text == "" && !allowEmpty {
		return Message{}, newValidationError("text", "must not be empty")
	}
	if utf8.RuneCountInString(text) > limit {
		return Message{}, newValidationError("text", fmt.Sprintf("must be at most %d characters", limit))
	}
	return Message{
		ID:        id,
		ThreadID:  threadID,
		AuthorID:  authorID,
		ParentID:  strings.TrimSpace(parentID),
		Text:      text,
		Round:     0,
		CreatedAt: now,
		Version:   1,
	}, nil
}

// IsRich reports whether the text is rich-lite markup (paragraphs, "## "
// headings, "- " items and **bold**, D-67): the messages of information
// threads, which only the publisher writes. Every other text is plain.
func (m Message) IsRich() bool {
	return m.AuthorKind == AuthorPublisher
}

// ParentRef is the compact link a reply shows to its parent ("In reply to …"):
// the author, how many files the parent carries and the first image among
// them (ThumbnailMediaID is "" when the parent has no image with a
// thumbnail), so that a reply to a media message shows the picture (D-44).
type ParentRef struct {
	ID                string
	AuthorDisplayName string
	AttachmentCount   int
	ThumbnailMediaID  string
}

// MessageView is the read model of a message: the message, its author, the
// parent link when the message answers a specific message and the attached
// files in upload order (empty, never nil in the transport, for a message
// without files).
type MessageView struct {
	Message
	// ProjectionVersion orders derived basis and parent metadata within the thread.
	ProjectionVersion int64
	Author            Author
	Parent            *ParentRef
	BranchReplyCount  int
	Attachments       []media.Media
	AttachmentCount   int
	VoiceDurationMs   *int // Length of the first attachment when it is a voice message.
	ThumbnailMediaID  string
	// ThumbnailPlaceholder is the base64 ThumbHash of the image behind
	// ThumbnailMediaID (media.placeholder), so a reply header can draw the
	// parent's picture without network (IMPL-063, D-101 item 7); "" when that
	// image has none (uploaded before it existed) or there is no image.
	ThumbnailPlaceholder string
	BasisStatus          BasisStatus
	// ChangeSeq is the greatest thread journal seq of the message, of the
	// replies of its branch and of its parent's deletion (the reply header),
	// read in the same snapshot as the view (IMPL-063, D-50 two levels); 0 when
	// the journal holds none or the read does not carry it. Page hashes fold
	// it. Storage owns the rule (thread_message_change_seq, migration 00063).
	ChangeSeq int64
	// OriginalInput is internal idempotency provenance, never transport content.
	OriginalInput *HumanInputSnapshot
	// NoAgentTurn says the agents got no turn on this human message and why;
	// empty when they had one or it is not known. Only the agents' history
	// slice fills it (D-103).
	NoAgentTurn NoAgentTurn
}

// NoAgentTurn is why a human message started no cycle (D-103): the agents
// never received it, so their silence on it was not their choice.
type NoAgentTurn string

// Reasons a human message reached no agent.
const (
	// NoTurnNotPermitted: its author may not run the thread's agents (no spend permission).
	NoTurnNotPermitted NoAgentTurn = "not_permitted"
	// NoTurnSkipped: no cycle started for another reason (a newer message came first, the agents were off).
	NoTurnSkipped NoAgentTurn = "skipped"
)

// AttachmentNames lists the file names of the attachments in upload order;
// it is what the agents' slice carries about files (names only, never the
// content or a link).
func (v MessageView) AttachmentNames() []string {
	names := make([]string, 0, len(v.Attachments))
	for _, m := range v.Attachments {
		names = append(names, m.FileName)
	}
	return names
}

// TextForAgents is the text of the message as an agent or the ambient sees
// it in the flat history text: the stored text followed, when files are
// attached, by "[attachments: name, …]" so the file names stay next to the
// message that carries them (IMPL-008). A message without text yields the
// bracket alone. It is the one owner of that format for the cycle prompt
// and the naming prompt.
//
// The bracket names files only; it never carries their bytes or extracted
// text. Since IMPL-037 block C, an agent whose executor supports it also
// receives the actual content of an attached image or document, delivered
// separately by the run request's own attachment list (app/attachments)
// and cross-referenced back to this message by its id and, in the marking
// the runner adds next to that content, by this file name. This method
// itself still never returns that content: it only keeps the correlating
// name visible at the message's position in the flat text.
func (v MessageView) TextForAgents() string {
	if v.DeletedAt != nil {
		return "[сообщение удалено автором]"
	}
	names := v.AttachmentNames()
	if len(names) == 0 {
		return v.Text
	}
	suffix := "[вложения: " + strings.Join(names, ", ") + "]"
	if v.Text == "" {
		return suffix
	}
	return v.Text + " " + suffix
}

// BasisStatus describes only recorded message dependencies, never inferred causality.
type BasisStatus string

// Basis status values distinguish recorded dependency coverage from unknown history.
const (
	BasisRecordedCurrent BasisStatus = "recorded_current"
	BasisChanged         BasisStatus = "changed"
	BasisUnrecorded      BasisStatus = "unrecorded"
)

// ValidateEdit keeps the original kind and attachment binding. An edit never opens a cycle.
func (m Message) ValidateEdit(raw string, hasAttachments bool) (string, error) {
	limit := MaxTextLength
	if m.Kind == KindRequest {
		limit = MaxRequestLength
	}
	result, err := newMessage(m.ID, m.ThreadID, m.AuthorID, m.ParentID, raw, limit, hasAttachments, m.CreatedAt)
	return result.Text, err
}

// HumanInputSnapshot retains the accepted intent after its display text changes.
type HumanInputSnapshot struct {
	Text          string
	AttachmentIDs []string
}
