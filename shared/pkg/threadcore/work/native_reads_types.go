package work

import "fmt"

// NativeReadInputError identifies the exact invalid selector or continuation field. It is a validation refusal, not a
// permission decision: callers may correct the named field without inferring that the underlying source is forbidden.
type NativeReadInputError struct {
	Operation NativeReadOperation
	Field     string
	TargetID  string
	Problem   string
}

func (e NativeReadInputError) Error() string {
	return fmt.Sprintf("%s: %s %s: %s", ErrInvalid, e.Operation, e.Field, e.Problem)
}

// Unwrap preserves the ordinary invalid-input sentinel for callers that do not need field-level recovery.
func (e NativeReadInputError) Unwrap() error { return ErrInvalid }

// NativeReadOperation names one bounded, participant-scoped read from a work.
type NativeReadOperation string

const (
	// NativeListParticipants lists the participants the current attempt is shown in its context.
	NativeListParticipants NativeReadOperation = "list_participants"
	// NativeListTasks lists the tasks selected by the current attempt's existing context scope.
	NativeListTasks NativeReadOperation = "list_tasks"
	// NativeListSources lists exact primary source identities in bounded pages.
	NativeListSources NativeReadOperation = "list_sources"
	// NativeReadSource reads one exact goal, message, condition, answer, peer message, or result source.
	NativeReadSource NativeReadOperation = "read_source"
	// NativeReadResultPacket reads the exact canonical acceptance packet pages for a part the participant may accept.
	NativeReadResultPacket NativeReadOperation = "read_result_packet"
	// NativeListAttachments lists the files of the messages the data layer of the current attempt shows, with their state.
	NativeListAttachments NativeReadOperation = "list_attachments"
	// NativeReadAttachment returns the facts of one file of such a message, by the id in SourceID; the bytes are on the computer, and its
	// host reads them for the participant.
	NativeReadAttachment NativeReadOperation = "read_attachment"
	// NativeReadContinuation reads the pages of the note of the previous work a work continues; the representative and the cooperator only
	// (IMPL-071 Z7).
	NativeReadContinuation NativeReadOperation = "continuation"
)

// NativeAttachmentRecord is one file of a message the participant may read.
type NativeAttachmentRecord struct {
	VoiceDurationMs int  `json:",omitempty"`
	VoiceOwn        bool `json:",omitempty"`
	ID              string
	MessageID       string
	Name            string
	ContentType     string
	Bytes           int64
	SHA256          string
	State           FileState
	Reason          string `json:",omitempty"`
	// MessageSeq orders the messages: the computer copies the files of the newest first.
	MessageSeq int64
	// Incoming marks the files of the message the turn answers: the message of the goal of the item, or the newest answer to one of
	// its questions. The computer hands its images to the model.
	Incoming bool `json:",omitempty"`
	// Path is where the computer copies a delivered file in the session of a turn, relative to it.
	Path string `json:",omitempty"`
	// Outbound marks a file attached to a text of an agent (a result or a question), not to a message of a person: MessageID is then the
	// id of that text, TextKind its kind, and the file is "delivered" while the computer holds its bytes (announced or stored).
	Outbound bool   `json:",omitempty"`
	TextKind string `json:",omitempty"`
	// SourceID is the root file the bytes of an outbound file are kept under when it was attached by the id of another file: the computer
	// reads and copies the bytes by that id.
	SourceID string `json:",omitempty"`
}

// NativeSourceKind names an exact primary source that ReadNative can return.
type NativeSourceKind string

// Native source kinds select the original primary records a participant can read.
const (
	// NativeSourceItemGoal identifies the original goal of a visible task.
	NativeSourceItemGoal     NativeSourceKind = "item_goal"
	NativeSourceHumanMessage NativeSourceKind = "human_message"
	NativeSourceCondition    NativeSourceKind = "condition"
	NativeSourceQuestion     NativeSourceKind = "question_answer"
	NativeSourcePeerMessage  NativeSourceKind = "peer_message"
	NativeSourceResult       NativeSourceKind = "result"
)

// ReadNativeInput selects a typed read from the current attempt. The execution request binds the reader; the work and
// participant are derived from that attempt, never accepted as caller-selected scope. SourceID and ItemID are exact opaque
// ids: the core does not trim, normalize, or rewrite them. Version and Cursor from a previous page must be passed unchanged.
// MaxBytes bounds full record content in one response, not the fixed metadata envelope; zero chooses a safe default.
type ReadNativeInput struct {
	ExecutionRequestID string
	Operation          NativeReadOperation
	ItemID             string
	SourceKind         NativeSourceKind
	SourceID           string
	Version            string
	Cursor             string
	MaxBytes           int
}

// AcceptancePageRef identifies one whole page of the canonical acceptance packet. PageNumber is one-based and the
// PacketVersion is the digest produced by acceptResult; only a page actually returned whole by read_result_packet carries
// a ref. A host stores these refs with the participant and attempt that received them.
type AcceptancePageRef struct {
	ItemID        string
	PacketVersion string
	PageNumber    int
}

// AcceptancePageCoverage is supplied by the host from its server-side read receipts, never from model output. Current
// contains refs read during the attempt being judged; Prior contains refs from eligible completed attempts of that same
// participant. Failed, cancelled, unknown-effect, superseded and other participants' receipts do not belong in either
// slice. The kernel checks these refs against the current canonical packet and computes Current minus Prior for progress.
type AcceptancePageCoverage struct {
	ParticipantID string
	Current       []AcceptancePageRef
	Prior         []AcceptancePageRef
	// TreeFixed reports that the work core of the computer fixed the version of the tree of the work just before the acceptance is
	// applied, and TreeDigest is that version, empty when none could be fixed (IMPL-072 A7.5). A part of a batch with checks is
	// accepted only on the version its checks passed on; without a fixed version it is not accepted.
	TreeFixed  bool
	TreeDigest string
	// Trees binds a separately fixed tree to each part in a combined acceptance.
	Trees map[string]AcceptanceTree
	// Delivery is a successful check of the project's external delivery performed by the host.
	Delivery                *ProjectDeliveryProof
	ProjectVersion          *ProjectVersionCheck
	DeliveryReviewBasis     *ProjectDeliveryBasis
	DeliveryReviewWatermark string
	// MergeCheck is what the computer found in the files of a task that combines two finished parts.
	MergeCheck *ProjectMergeCheck
}

// AcceptanceTree records whether the host fixed a part's tree and the version it found.
type AcceptanceTree struct {
	Fixed  bool
	Digest string
}

// NativeReadPage is the result of one typed page. Exactly one of Participants, Tasks, Sources, Source, or ResultPacket is populated.
// Role is the role frozen on the current attempt. Participant grants describe frozen effective configuration only;
// they confer no authority and do not establish machine tool availability.
type NativeReadPage struct {
	WorkID             string
	ExecutionRequestID string
	ParticipantID      string
	ItemID             string
	Role               string
	Operation          NativeReadOperation
	Version            string
	NextCursor         string                    `json:",omitempty"`
	Participants       []NativeParticipantRecord `json:",omitempty"`
	Sources            []NativeSourceRef         `json:",omitempty"`
	Tasks              []NativeTaskRecord        `json:",omitempty"`
	Source             *NativeSourceRecord       `json:",omitempty"`
	ResultPacket       *NativeResultPacketPage   `json:",omitempty"`
	InboxSources       []NativeSourceRef         `json:",omitempty"`
	Attachments        []NativeAttachmentRecord  `json:",omitempty"`
	Continuation       *NativeContinuationPage   `json:",omitempty"`
	AcceptancePages    []AcceptancePageRef       `json:",omitempty"`
}

// NativeParticipantRecord contains participant identity, roles and optional frozen effective grant metadata within
// the reader's existing participant scope. Grants confer no authority or machine tool availability.
type NativeParticipantRecord struct {
	ID             string
	Kind           ParticipantKind
	Roles          []string    `json:",omitempty"`
	DefaultRole    string      `json:",omitempty"`
	RoleGrants     []RoleGrant `json:",omitempty"`
	Self           bool        `json:",omitempty"`
	Representative bool        `json:",omitempty"`
}

// NativeTaskRecord describes one task inside the current attempt's visibility scope. Short goals are returned whole;
// a long goal is explicitly absent and is read in full through GoalSourceID with read_source. Source lists are separate
// bounded pages, so arbitrarily long historical source lists cannot prevent reading task metadata.
type NativeTaskRecord struct {
	ID               string
	Version          string
	Revision         int64
	ParentID         string `json:",omitempty"`
	RootItemID       string
	SourceMessageID  string `json:",omitempty"`
	AuthorID         string `json:",omitempty"`
	RootAuthorID     string `json:",omitempty"`
	LeadID           string `json:",omitempty"`
	AssigneeID       string `json:",omitempty"`
	Role             string `json:",omitempty"`
	State            ItemState
	Kind             ItemKind
	Goal             string `json:",omitempty"`
	GoalBytes        int
	GoalComplete     bool
	GoalSourceID     string
	DependsOn        []string `json:",omitempty"`
	ReviewOf         string   `json:",omitempty"`
	FixOf            string   `json:",omitempty"`
	ResultAttemptID  string   `json:",omitempty"`
	ResultAuthorID   string   `json:",omitempty"`
	ResultVersion    string   `json:",omitempty"`
	ConditionIDs     []string `json:",omitempty"`
	QuestionIDs      []string `json:",omitempty"`
	PeerMessageIDs   []string `json:",omitempty"`
	ResultAttemptIDs []string `json:",omitempty"`
}

// NativeSourceRecord holds the source's exact identity and metadata. Blocks are complete values on the first page that
// fits them, or byte ranges that continue on later pages; concatenating Text for each Field/SourceID/Index gives the full
// source without summaries or lost bytes.
type NativeSourceRecord struct {
	Kind            NativeSourceKind
	ID              string
	Version         string
	WorkID          string
	ItemID          string            `json:",omitempty"`
	RootItemID      string            `json:",omitempty"`
	ParentID        string            `json:",omitempty"`
	SourceMessageID string            `json:",omitempty"`
	AuthorID        string            `json:",omitempty"`
	RecordedBy      string            `json:",omitempty"`
	Role            string            `json:",omitempty"`
	State           ItemState         `json:",omitempty"`
	AttemptID       string            `json:",omitempty"`
	ParticipantID   string            `json:",omitempty"`
	QuestionID      string            `json:",omitempty"`
	AnswerMessageID string            `json:",omitempty"`
	Answered        bool              `json:",omitempty"`
	Blocks          []NativeTextBlock `json:",omitempty"`
}

// NativeTextBlock is one source field or evidence entry. Offset and TotalBytes count UTF-8 bytes in the exact source
// string; Complete marks the final range. Index distinguishes repeated evidence fields.
type NativeTextBlock struct {
	Field      string
	SourceID   string
	AuthorID   string `json:",omitempty"`
	Index      int    `json:",omitempty"`
	Text       string
	Offset     int
	TotalBytes int
	Complete   bool
}

// NativeResultPacketPage is a whole page of the same acceptance packet rendered by the normal context producer.
type NativeResultPacketPage struct {
	ItemID        string
	PacketVersion string
	PageNumber    int
	PageCount     int
	Text          string
}

// NativeSourceRef names an authorized primary source without granting access to unrelated assignment content.
type NativeSourceRef struct {
	Kind   NativeSourceKind
	ID     string
	ItemID string `json:",omitempty"`
}
