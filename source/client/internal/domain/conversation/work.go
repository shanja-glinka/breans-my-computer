package conversation

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Purpose says what a conversation is for: an ordinary chat, or the
// conversation with the representative of a work (IMPL-067 B5, D-112).
type Purpose string

// Conversation purposes. The empty purpose of a value built without a store
// reads as a chat.
const (
	PurposeChat Purpose = "chat"
	PurposeWork Purpose = "work"
)

// Work conversation limits.
const (
	// MaxProjectLabelBytes bounds the project label, a plain label and not an entity.
	MaxProjectLabelBytes = 80
	// MaxWorkGroupPeople bounds the people other than the owner of a group work conversation.
	MaxWorkGroupPeople = 32
	// MaxWorkTextBytes bounds the text of one message handed to a work (64 KiB).
	MaxWorkTextBytes = 64 << 10
	// MaxWorkReplyKeyBytes is the longest dedup key stored as it is; a longer one is hashed.
	MaxWorkReplyKeyBytes = 128
)

// Work conversation errors as Messenger presents them (IMPL-067 B5).
var (
	// ErrWorkConversation: the operation is not allowed in a work conversation.
	ErrWorkConversation = errors.New("this is not allowed in a work conversation")
	// ErrEditLockedDelivered: the message was already offered to the work.
	ErrEditLockedDelivered = errors.New("the message was already handed to the work")
	// ErrComputerUnavailable: the owner has no connected computer for the work.
	ErrComputerUnavailable = errors.New("no connected computer for the work")
	// ErrComputerConsentRequired: the owner has not confirmed «use my sign-in» for the computer (D-165); the wizard of «My
	// computer» asks for it. The private terminal stays open for diagnosis.
	ErrComputerConsentRequired = errors.New("confirm the use of your sign-in on the computer")
	// ErrComputerRequired: several computers are connected and none was chosen.
	ErrComputerRequired = errors.New("choose the computer for the work")
	// ErrWorkShellUnsupported: the computer of the work does not announce the terminal (an older program, no tmux, or its probe did not pass).
	ErrWorkShellUnsupported = errors.New("the computer of the work does not offer a terminal")
	// ErrWorkShellRevoked: the work was bound to another computer or folder since the terminal was opened; it no longer connects.
	ErrWorkShellRevoked = errors.New("the work moved to another computer; the terminal is closed")
	// ErrWorkspaceRequired: the assembly needs a work folder that the web cannot choose.
	ErrWorkspaceRequired = errors.New("the assembly needs a work folder chosen on the computer")
	// ErrAttachmentsUnsupported: Core answers that it does not serve the attachments of a work message (the answer of an older Core).
	ErrAttachmentsUnsupported = errors.New("attachments are not supported in a work conversation")
	// ErrRepresentativeUnavailable: the representative is disabled or deleted.
	ErrRepresentativeUnavailable = errors.New("the representative is unavailable")
	// ErrWorkCreationClosed: the creation cannot be retried now.
	ErrWorkCreationClosed = errors.New("the work creation cannot be retried")
	// ErrTeamAckRequired: the team the work is made from was changed by an administrator and its owner has not
	// confirmed that revision (K24).
	ErrTeamAckRequired = errors.New("the owner must confirm the change to the team first")
	// ErrWorkUnavailable: Core could not answer a work operation now.
	ErrWorkUnavailable = errors.New("the work service is unavailable")
	// ErrWorkOnlyOwner: only the owner of the work may do this (the right to assign work, D-114).
	ErrWorkOnlyOwner = errors.New("only the owner of the work may do this")
	// ErrNotWorkMember: the person is not an active human member of the work conversation.
	ErrNotWorkMember = errors.New("the person is not a member of the work conversation")
	// ErrWorkAssignLimit: the person has too many unfinished hand-overs to the work (D-114 item 7).
	ErrWorkAssignLimit = errors.New("too many unfinished assignments to the work")
	// ErrWorkCreateRate reports that the owner reached the public work-creation rate.
	ErrWorkCreateRate = errors.New("too many work conversations created")
)

// Limits of the right to assign work (D-114 item 7).
const (
	// DefaultWorkAssignLimit is how many unfinished hand-overs one assigner may have by default.
	DefaultWorkAssignLimit = 8
	// MaxWorkAssignLimit bounds the configured limit; it is also the batch of one status read.
	MaxWorkAssignLimit = 64
)

// IsWork reports a work conversation.
func (c Conversation) IsWork() bool { return c.Purpose == PurposeWork }

// NormalizeProjectLabel trims the label of a work conversation and checks its
// bound; an empty label is allowed.
func NormalizeProjectLabel(label string) (string, error) {
	label = strings.TrimSpace(label)
	if !utf8.ValidString(label) || len(label) > MaxProjectLabelBytes {
		return "", Invalid("projectLabel must be valid UTF-8 of at most 80 bytes")
	}
	return label, nil
}

// WorkMemberIDs validates and sorts the people of a work conversation besides
// its owner: none for a personal one, distinct people for a group.
func WorkMemberIDs(kind Kind, ownerID string, ids []string) ([]string, error) {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == "" || id == ownerID {
			continue
		}
		out = append(out, id)
	}
	slices.Sort(out)
	out = slices.Compact(out)
	switch {
	case kind == KindPersonal && len(out) > 0:
		return nil, Invalid("a personal work conversation has no other people")
	case len(out) > MaxWorkGroupPeople:
		return nil, Invalid("too many people")
	}
	return out, nil
}

// WorkDeliveryState is the intake state of one message handed to a work. The
// final state of the command lives in Core and is read through.
type WorkDeliveryState string

// Work delivery states.
const (
	// DeliveryQueued: not yet taken by Core; the sender offers it in the order of the queue.
	DeliveryQueued WorkDeliveryState = "queued"
	// DeliveryHandedOver: Core queued the command (the first confirmation).
	DeliveryHandedOver WorkDeliveryState = "handed_over"
	// DeliveryInvalid: Core refused the command; terminal.
	DeliveryInvalid WorkDeliveryState = "invalid"
	// DeliveryNotDelivered: the message was never offered; terminal (only_owner, deleted).
	DeliveryNotDelivered WorkDeliveryState = "not_delivered"
)

// Reasons of a terminal delivery.
const (
	// ReasonOnlyOwner: only the owner of the work may hand messages to it.
	ReasonOnlyOwner = "only_owner"
	// ReasonDeleted: the author deleted the message before it was offered.
	ReasonDeleted = "deleted"
	// ReasonAccessRevoked: the author left, was removed or banned before the message was first offered (D-114).
	ReasonAccessRevoked = "access_revoked"
	// ReasonFilesUnsupported: the message carries files and Core does not serve the files of a work (IMPL-071 P7, stage 4); the
	// message is refused, the text is not handed over without them.
	ReasonFilesUnsupported = "files_unsupported"
	// ReasonComputerOutdated: the message carries files and the work's computer does not announce them (work_files_v1); the
	// interface asks the person to update the computer.
	ReasonComputerOutdated = "computer_outdated"
	// ReasonFilesLimit: a file, the message, the work or the owner is over its limit of files.
	ReasonFilesLimit = "files_limit"
	// ReasonFilesRefused: Core refused the files of the message (a file it does not know, one held by another place, a conflict).
	ReasonFilesRefused = "files_refused"
	// ReasonReplySourceChanged: a message the person replied to was edited or deleted, or lost a file, before the message was first offered to
	// Core, so nothing was handed over; the person may send the message again (IMPL-071 P8, D-145).
	ReasonReplySourceChanged = "reply_source_changed"
	// ReasonDeliveryStoppedReceiptUnknown: a message quoted by the reply block changed after an offer began and Core's receipt is not known;
	// the delivery is stopped, and Core's own answer, when it comes, says what became of the command (IMPL-071 P8, D-145).
	ReasonDeliveryStoppedReceiptUnknown = "delivery_stopped_receipt_unknown"
	// ReasonReplyNotSeen is the note of a message handed over without its reply block: the computer of the work cannot take it yet (it does
	// not announce work_reply_v1) or Core does not know the route. The conversation says that the agent does not see what the person
	// replied to; the client words it (IMPL-071 P8).
	ReasonReplyNotSeen = "reply_not_seen"
	// ReasonHostOutdated is a hold, not a terminal reason: the work's computer cannot record the author of a
	// delegated message yet; the message stays queued and is offered again (D-114).
	ReasonHostOutdated = "host_outdated"
)

// WorkDelivery is the receipt of one message of a work conversation.
type WorkDelivery struct {
	MessageID      string
	ConversationID string
	WorkID         string
	// CommandID is WorkCommandID(MessageID).
	CommandID string
	State     WorkDeliveryState
	// Attempts counts the offers to Core; it is raised before the call, so a
	// message with attempts above zero is no longer editable.
	Attempts int
	// ReplyToQuestionID is the question this message answers, resolved when the message was queued.
	ReplyToQuestionID string
	ReplyToMessageID  string
	Reason            string
	// AuthorID is the person who wrote the message; empty in a receipt older than D-114 (the owner).
	AuthorID string
	// Delegated is set when AuthorID is not the owner and holds the owner's right to assign work; it is fixed
	// when the message is queued, so every offer carries the same authority.
	Delegated bool
	// ReplyBlock is the reply block frozen with the message: the bytes of the encoded chain of quoted messages (workbridgev1.ReplyBlock), nil
	// for a message that is no reply or whose replied message the agent may not be given. ReplyUnseen says that the message was handed over
	// without the block because the work's computer or Core cannot take it (IMPL-071 P8).
	ReplyBlock  []byte
	ReplyUnseen bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// Terminal reports a state that never changes again.
func (s WorkDeliveryState) Terminal() bool { return s == DeliveryInvalid || s == DeliveryNotDelivered }

// Editable reports whether the message may still be edited or deleted: only
// while it is queued and was never offered to Core (attempts is raised before
// the call).
func (d WorkDelivery) Editable() bool { return d.State == DeliveryQueued && d.Attempts == 0 }

// WorkCommandID is the command id of a message handed to a work.
func WorkCommandID(messageID string) string { return "msg:" + messageID }

// WorkReplyKey is the dedup key of a reply of the representative: kind and the
// Core text id, hashed when the plain key would be too long.
func WorkReplyKey(kind, textID string) string {
	key := "work:" + kind + ":" + textID
	if len(key) <= MaxWorkReplyKeyBytes {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// WorkDecision is what a message of a work conversation does.
type WorkDecision int

// Work decisions.
const (
	// WorkNone: an ordinary message among the people; the work does not see it.
	WorkNone WorkDecision = iota
	// WorkQueue: the owner addressed the representative; the message goes to the work.
	WorkQueue
	// WorkOnlyOwner: another person addressed the representative; it is not executed.
	WorkOnlyOwner
)

// WorkDecide applies the addressing of D-72 to a message of a work
// conversation. targets are the addressed agents from [Addressees]: in a
// personal work conversation the representative is addressed by default, in a
// group only by an explicit mention or a reply to its message. A message
// addressed to the representative by someone other than the owner is executed
// only when canAssign says the owner explicitly allowed that person to assign
// work (D-114); otherwise it is not executed on the owner's behalf. canAssign
// is read under the lock of the conversation, the one setWorkAssigner takes.
func (c Conversation) WorkDecide(authorID string, targets []Target, canAssign bool) WorkDecision {
	switch {
	case !c.IsWork() || len(targets) == 0:
		return WorkNone
	case authorID != c.OwnerID && !canAssign:
		return WorkOnlyOwner
	default:
		return WorkQueue
	}
}

// MaskPlainSource is the source of a message that is stored plain because its format refused it: no place reads it as markdown,
// so from the first "||" it is the mask of six braille dots (D-183; the same conservative cut as the safe projection of a refused
// source). Which marks pair up is not worked out here, so a mark of any kind hides the rest.
func MaskPlainSource(text string) string {
	if before, _, found := strings.Cut(text, "||"); found {
		return before + SpoilerMask
	}
	return text
}

// WorkQuestionText is the text of a representative's message that relays the
// question of a participant of the work to the person. The words of the question
// follow the label on the same line when they start as a plain paragraph, so the
// one line the list of conversations shows says who asks and what (the list takes
// the first line of the text); a question that starts as another block (a list, a
// table, a quote, a heading, a chart) keeps its own paragraph, so its markup holds.
//
// The text is a source of a format that is not read (plain); a source that is read as markdown is labeled by
// [WorkQuestionContent], which never lets the label and the question change each other's meaning.
//
// No place reads this text as markdown, so a spoiler in it would be shown as written (D-183, review IMPL-078 F10): from the first "||"
// of the question the text is the mask of six braille dots, the same conservative cut as the safe projection of a refused source. Which
// marks pair up is not worked out here, so a mark of any kind hides the rest.
func WorkQuestionText(label, text string) string {
	text = MaskPlainSource(text)
	head := workQuestionHead(label)
	if startsAsParagraph(text) {
		return head + " " + text
	}
	return head + "\n\n" + text
}

// workQuestionHead is the words that say who asks: «Question (label):». The label is the name of a participant, text that the
// participant chose, so a line break or another control character in it becomes a space and nothing else is read in it.
func workQuestionHead(label string) string { return "Вопрос (" + workQuestionLabel(label) + "):" }

// workQuestionLabel is the label with every control character turned into a space.
func workQuestionLabel(label string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, label)
}

// WorkQuestionContent labels a question that is already parsed (review IMPL-078 F01). The label is added to the tree of the
// question, never to its source before the parse, so the marks of the label (a backtick, a bracket, two bars) cannot open or close
// anything in the words of the question, and the words of the question cannot change the label: a spoiler stays a spoiler, a code
// span stays where the author put it, and a heading underlined with dashes stays the heading.
//
// A question whose first block is a paragraph that starts as one (see [WorkQuestionText]) gets the label as a text node before
// the words of that paragraph, so the one line of a list reads «Question (name): words»; any other question gets a paragraph of the
// label before its blocks. The returned source is the text of the message: the label with every mark escaped, then the source
// of the question, joined by the same rule as the tree. c is not changed.
func WorkQuestionContent(label, text string, c Content) (content Content, source string) {
	head := workQuestionHead(label)
	out := c
	out.Blocks = make([]Node, 0, len(c.Blocks)+1)
	if len(c.Blocks) > 0 && c.Blocks[0].Kind == NodeParagraph && startsAsParagraph(text) {
		first := c.Blocks[0]
		first.Children = append([]Node{{Kind: NodeText, Text: head + " "}}, first.Children...)
		out.Blocks = append(out.Blocks, first)
		out.Blocks = append(out.Blocks, c.Blocks[1:]...)
		// The label is one node more than the question. A question that already fills the limit of nodes is kept valid by joining the
		// label to the text node it stands before, so the tree stays a tree and not a plain fallback (review IMPL-078 F10).
		if len(c.Blocks[0].Children) > 0 && c.Blocks[0].Children[0].Kind == NodeText && out.Validate() != nil {
			joined := c.Blocks[0]
			joined.Children = append([]Node(nil), c.Blocks[0].Children...)
			joined.Children[0].Text = head + " " + joined.Children[0].Text
			out.Blocks = append([]Node{joined}, c.Blocks[1:]...)
		}
		return out, "Вопрос (" + escapeMarks(workQuestionLabel(label)) + "): " + text
	}
	out.Blocks = append(out.Blocks, Node{Kind: NodeParagraph, Children: []Node{{Kind: NodeText, Text: head}}})
	out.Blocks = append(out.Blocks, c.Blocks...)
	return out, "Вопрос (" + escapeMarks(workQuestionLabel(label)) + "):\n\n" + text
}

// escapeMarks writes every ASCII mark of s (what is no letter, digit or space) after a backslash, which markdown reads as the
// mark itself and no delimiter of any kind; a mark that the markdown of the product adds (the two bars of a spoiler) is among them.
func escapeMarks(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < utf8.RuneSelf && r != ' ' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// startsAsParagraph reports whether the text opens with words of a paragraph: a letter, a digit that is no list number, or an opening quote
// or bracket, with no indent of a code block. Anything else (a mark of a list, a table, a quote, a heading, a fence, a tag) may be markup
// that the words before it would break, and the text is not joined to a line then.
func startsAsParagraph(text string) bool {
	if strings.HasPrefix(text, "    ") || strings.HasPrefix(text, "\t") {
		return false
	}
	trimmed := strings.TrimLeft(text, " ")
	r, size := utf8.DecodeRuneInString(trimmed)
	switch {
	case size == 0:
		return false
	case unicode.IsLetter(r):
		return true
	case unicode.IsDigit(r):
		rest := strings.TrimLeftFunc(trimmed, unicode.IsDigit)
		return !strings.HasPrefix(rest, ".") && !strings.HasPrefix(rest, ")")
	default:
		return strings.ContainsRune("«“„\"'(", r)
	}
}
