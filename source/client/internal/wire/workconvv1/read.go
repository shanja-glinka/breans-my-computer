package workconvv1

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

const (
	// PublishedThreadPage selects a scoped page of the Work thread.
	PublishedThreadPage = "threadPage"
	// ItemTexts selects a scoped page for one item.
	ItemTexts = "itemTexts"
	// TextFileAccess checks one text-file relationship before every delivery.
	TextFileAccess = "textFileAccess"
	// ReviewTextFacts reads the permitted owner-question count.
	ReviewTextFacts = "reviewTextFacts"
	// ReviewTextTitles reads latest authorized goal titles for a bounded item set.
	ReviewTextTitles = "reviewTextTitles"
	// MaxTitleRunes preserves the existing Work report limit.
	MaxTitleRunes = 400
	// MaxQuestionOptions is the most answers a question for the person offers (work.MaxQuestionOptions, D-131).
	MaxQuestionOptions = 8
	// MaxOptionLabelRunes bounds the label of an offered answer (work.MaxOptionLabelRunes).
	MaxOptionLabelRunes = 48
	// MaxOptionValueBytes bounds the text of an offered answer (work.MaxOptionValueBytes).
	MaxOptionValueBytes = 1200
	// MaxSheetBytes bounds the stored window of a question (agentsheet.MaxStoredBytes, D-183).
	MaxSheetBytes = 32 << 10
)

// TextOption is one answer a question for the person offers as a button (D-131): its label and the full text of the answer.
type TextOption struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// TextAnswer is the first answer of a question at the snapshot: its author, its text cut as a text is, its time, and whether the
// command that stored it was recorded as answering the window of that question (D-183; the text alone cannot say it).
type TextAnswer struct {
	AuthorID string    `json:"authorId"`
	Body     string    `json:"body"`
	At       time.Time `json:"at"`
	ViaSheet bool      `json:"viaSheet"`
}

// QuestionState is the state of a question for the person at the snapshot, from which the reader derives what the existing thread
// read derives (presentOffer, presentSheet): AwaitsAnswer while its item waits for an answer, WorkStopped once the whole work was stopped
// (D-131 item 5), and Answer once it has its first answer.
type QuestionState struct {
	AwaitsAnswer bool        `json:"awaitsAnswer"`
	WorkStopped  bool        `json:"workStopped"`
	Answer       *TextAnswer `json:"answer,omitempty"`
}

// TextKey gives one original text its stable identity across projections and baselines.
type TextKey struct {
	ContainerID string `json:"containerId"`
	Kind        string `json:"kind"`
	TextID      string `json:"textId"`
}

func (k TextKey) valid() bool {
	return workleasev1.ValidIDs(k.ContainerID, k.Kind, k.TextID)
}

// ExchangeSource references the original Work authorization of imported words: the permanent publication scope of the source Work
// (owner, Work, container, conversation) and the exchange (IMPL-083 W8C-06).
type ExchangeSource struct {
	OwnerID        string `json:"ownerId"`
	WorkID         string `json:"workId"`
	ContainerID    string `json:"containerId"`
	ConversationID string `json:"conversationId"`
	ExchangeID     string `json:"exchangeId"`
}

// ExchangeView is the exchange with another Work that a text of the kind exchange stands for, as the thread shows it: the exchange and
// the owner's own id of the other Work, the task it comes from and the one it became, its author, the exchange it answers, its step and
// reason, and the first line of the source task. Out marks an exchange this Work sent: its words are the Work's own, and only an
// exchange it received carries words of the other Work. A text whose words are withheld keeps no source title.
type ExchangeView struct {
	ExchangeID   string `json:"exchangeId"`
	Out          bool   `json:"out,omitempty"`
	PeerWorkID   string `json:"peerWorkId,omitempty"`
	Kind         string `json:"kind"`
	SourceItemID string `json:"sourceItemId,omitempty"`
	AuthorID     string `json:"authorId,omitempty"`
	ReplyTo      string `json:"replyTo,omitempty"`
	ItemID       string `json:"itemId,omitempty"`
	State        string `json:"state"`
	Reason       string `json:"reason,omitempty"`
	SourceTitle  string `json:"sourceTitle,omitempty"`
}

// MaxCodeBytes bounds a code of a thread text: a service action, and the kind, state and reason of an exchange.
const MaxCodeBytes = 64

func (v ExchangeView) valid() bool {
	return workleasev1.ValidIDs(v.ExchangeID) && optionalIDs(v.PeerWorkID, v.SourceItemID, v.AuthorID, v.ReplyTo, v.ItemID) &&
		code(v.Kind, true) && code(v.State, true) && code(v.Reason, false) &&
		utf8.ValidString(v.SourceTitle) && utf8.RuneCountInString(v.SourceTitle) <= MaxTitleRunes
}

// code checks a bounded code; required says it may not be empty.
func code(code string, required bool) bool {
	return (code != "" || !required) && len(code) <= MaxCodeBytes && utf8.ValidString(code)
}

// Bounds of the values of a service line (WorkText.ServiceParams), the bounds the Work projection holds them to.
const (
	// MaxServiceParams bounds the values one text carries.
	MaxServiceParams = 4
	// MaxServiceParamKeyBytes bounds the key of a value.
	MaxServiceParamKeyBytes = 16
	// MaxServiceParamValueBytes bounds a value.
	MaxServiceParamValueBytes = 256
)

// ServiceParam is one named value of a service line: Key is a short lower-case word (peer, message_id, code), Value the text that fills it in
// in the words a client shows for the service action.
type ServiceParam struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// serviceParams reports whether the values of a service line are within their bounds: at most MaxServiceParams, each with a key of lower-case
// letters and underscores and a valid value without control characters, and no key twice.
func serviceParams(params []ServiceParam) bool {
	if len(params) > MaxServiceParams {
		return false
	}
	for i, p := range params {
		if p.Key == "" || len(p.Key) > MaxServiceParamKeyBytes || strings.IndexFunc(p.Key, func(r rune) bool { return (r < 'a' || r > 'z') && r != '_' }) >= 0 ||
			len(p.Value) > MaxServiceParamValueBytes || !utf8.ValidString(p.Value) || strings.IndexFunc(p.Value, func(r rune) bool { return r < ' ' || r == 0x7f }) >= 0 {
			return false
		}
		for _, q := range params[:i] {
			if q.Key == p.Key {
				return false
			}
		}
	}
	return true
}

// RoutineProjectUpdateParam identifies an optional project report in the existing Work text parameters.
func RoutineProjectUpdateParam() ServiceParam {
	return ServiceParam{Key: "project_update", Value: "routine"}
}

// WorkText describes one canonical revision or a masked/tombstoned view of it. A text of the journal lane mirrors one text of the
// Work thread of Core with its thread position (Ord), its time (At) and the facts the thread shows: whom it addresses, the text it
// replies to, the service action it is the line of, and the exchange a text of the kind exchange stands for. Seq is the journal position
// of the text: an item's texts are ordered by it, as the legacy read orders them (seq, kind, text id).
type WorkText struct {
	TextKey
	At               time.Time       `json:"at,omitzero"`
	AddressedTo      string          `json:"addressedTo,omitempty"`
	ReplyToID        string          `json:"replyToId,omitempty"`
	ServiceAction    string          `json:"serviceAction,omitempty"`
	ServiceParams    []ServiceParam  `json:"serviceParams,omitempty"`
	ExchangeView     *ExchangeView   `json:"exchangeView,omitempty"`
	ItemID           string          `json:"itemId,omitempty"`
	SourceEventID    string          `json:"sourceEventId"`
	SourceMessageID  string          `json:"sourceMessageId,omitempty"`
	SourceCommandID  string          `json:"sourceCommandId,omitempty"`
	Revision         int64           `json:"revision"`
	Seq              int64           `json:"seq,omitempty"`
	MessageID        string          `json:"messageId,omitempty"`
	Ord              int64           `json:"ord,omitempty"`
	AuthorID         string          `json:"authorId"`
	RepresentativeID string          `json:"representativeId,omitempty"`
	FormatRevision   int64           `json:"formatRevision"`
	AudienceRevision int64           `json:"audienceRevision"`
	OwnerOnly        bool            `json:"ownerOnly"`
	ToPerson         bool            `json:"toPerson"`
	Deleted          bool            `json:"deleted"`
	Body             string          `json:"body,omitempty"`
	BodyDigest       string          `json:"bodyDigest,omitempty"`
	FullSize         int64           `json:"fullSize,omitempty"`
	FileIDs          []string        `json:"fileIds,omitempty"`
	FromExchange     bool            `json:"fromExchange"`
	FromWorkID       string          `json:"fromWorkId,omitempty"`
	Exchange         *ExchangeSource `json:"exchange,omitempty"`
	WordsHidden      string          `json:"wordsHidden,omitempty"`
	// Options and Sheet are what a question for the person offers, as stored with the text (D-131, D-183: the window's checked
	// specification in its canonical JSON), and Question its state at the snapshot; all three are present for a question only, and
	// a question that is not deleted always has its state. ViaSheet marks an answer the window sent ([TextAnswer.ViaSheet]).
	Options  []TextOption    `json:"options,omitempty"`
	Sheet    json.RawMessage `json:"sheet,omitempty"`
	Question *QuestionState  `json:"question,omitempty"`
	ViaSheet bool            `json:"viaSheet"`
}

// IsRoutineProjectUpdate reports whether this text is eligible for notification coalescing.
func (t WorkText) IsRoutineProjectUpdate() bool {
	return t.Kind == "result" && t.ServiceAction == "" && len(t.FileIDs) == 0 &&
		slices.Contains(t.ServiceParams, RoutineProjectUpdateParam())
}

// validQuestion checks the question facts: none outside a question, and for a question the bounded options or window (never
// both, as the projection stores them) and its state; an answer from the window needs a window.
func (t WorkText) validQuestion() bool {
	if t.ViaSheet && (t.Kind != "answer" || t.Deleted) {
		return false
	}
	if t.Kind != "question" || t.Deleted {
		return len(t.Options) == 0 && len(t.Sheet) == 0 && t.Question == nil
	}
	if t.Question == nil || len(t.Options) > MaxQuestionOptions || len(t.Sheet) > MaxSheetBytes ||
		(len(t.Options) > 0 && len(t.Sheet) > 0) {
		return false
	}
	for _, o := range t.Options {
		if o.Label == "" || o.Value == "" || !utf8.ValidString(o.Label) || !utf8.ValidString(o.Value) ||
			utf8.RuneCountInString(o.Label) > MaxOptionLabelRunes || len(o.Value) > MaxOptionValueBytes {
			return false
		}
	}
	if len(t.Sheet) > 0 && (!json.Valid(t.Sheet) || !bytes.HasPrefix(bytes.TrimLeft(t.Sheet, " \t\r\n"), []byte("{"))) {
		return false
	}
	if a := t.Question.Answer; a != nil {
		return workleasev1.ValidIDs(a.AuthorID) && len(a.Body) <= workleasev1.MaxTextBytes && utf8.ValidString(a.Body) &&
			workleasev1.ValidTime(a.At) && (!a.ViaSheet || len(t.Sheet) > 0)
	}
	return true
}

func (t WorkText) validFor(s WorkScope) bool {
	if !t.valid() || t.ContainerID != s.ContainerID ||
		!workleasev1.ValidIDs(t.SourceEventID, t.AuthorID) || t.Revision < 1 ||
		t.FormatRevision < 1 || t.AudienceRevision < 1 || t.Ord < 0 || t.Seq < 0 ||
		!optionalIDs(t.ItemID, t.MessageID, t.RepresentativeID, t.SourceMessageID, t.SourceCommandID) ||
		len(t.Body) > workleasev1.MaxTextBytes || !utf8.ValidString(t.Body) ||
		t.FullSize < int64(len(t.Body)) || len(t.FileIDs) > workleasev1.MaxBatch ||
		!workleasev1.ValidIDs(t.FileIDs...) || (t.ToPerson && t.Kind != "question") || !t.validQuestion() ||
		(!t.At.IsZero() && !workleasev1.ValidTime(t.At)) || !optionalIDs(t.AddressedTo, t.ReplyToID) ||
		!code(t.ServiceAction, false) || !serviceParams(t.ServiceParams) || (t.ExchangeView != nil && (t.Kind != "exchange" || !t.ExchangeView.valid())) {
		return false
	}
	if t.WordsHidden != "" && t.ExchangeView != nil && t.ExchangeView.SourceTitle != "" {
		return false
	}
	if t.WordsHidden != "" && t.WordsHidden != "unconfirmed" && t.WordsHidden != "not_personal" {
		return false
	}
	if t.Deleted || t.WordsHidden != "" {
		if t.Body != "" || t.BodyDigest != "" || t.FullSize != 0 || len(t.FileIDs) != 0 {
			return false
		}
	} else if !workleasev1.ValidDigest(t.BodyDigest) {
		return false
	}
	if p := t.Exchange; p != nil {
		return t.FromExchange && p.OwnerID == s.OwnerID && p.WorkID == t.FromWorkID && p.WorkID != s.WorkID &&
			workleasev1.ValidIDs(p.WorkID, p.ContainerID, p.ConversationID, p.ExchangeID)
	}
	return (!t.FromExchange && t.FromWorkID == "") || (t.FromExchange && t.WordsHidden == "unconfirmed" &&
		(t.FromWorkID == "" || workleasev1.ValidIDs(t.FromWorkID)))
}

func optionalIDs(ids ...string) bool {
	for _, id := range ids {
		if id != "" && !workleasev1.ValidIDs(id) {
			return false
		}
	}
	return true
}

// ReadSnapshot pins multiple reads to one immutable visibility revision. RewriteSeq counts the replacements of the visible texts of the
// Work (IMPL-083 phase 5 R2-CORE-03): a replacement moves it even when the horizon and the revision stay, so a reader that pinned the thread
// before it starts the thread again.
type ReadSnapshot struct {
	Scope             WorkScope `json:"scope"`
	VisibleRevisionID string    `json:"visibleRevisionId"`
	VisibleThrough    int64     `json:"visibleThrough"`
	RewriteSeq        int64     `json:"rewriteSeq"`
}

func (s ReadSnapshot) valid() bool {
	return s.Scope.Valid() && workleasev1.ValidIDs(s.VisibleRevisionID) && s.VisibleThrough >= 0 && s.RewriteSeq >= 0
}

// ReadRequest binds a Core-authorized actor to one exact query and Work scope.
type ReadRequest struct {
	wire.Header
	Issuer    string        `json:"issuer"`
	Scope     WorkScope     `json:"scope"`
	ActorID   string        `json:"actorId"`
	Operation string        `json:"operation"`
	Snapshot  *ReadSnapshot `json:"snapshot,omitempty"`
	ItemID    string        `json:"itemId,omitempty"`
	ItemIDs   []string      `json:"itemIds,omitempty"`
	Text      *TextKey      `json:"text,omitempty"`
	FileID    string        `json:"fileId,omitempty"`
	AfterOrd  int64         `json:"afterOrd,omitempty"`
	Limit     int           `json:"limit,omitempty"`
}

// Validate checks the authorized query shape, page bounds and exact read variant.
func (r ReadRequest) Validate() error {
	if r.Issuer != wire.ServiceCore || !r.Scope.Valid() || !workleasev1.ValidIDs(r.ActorID) ||
		(r.Snapshot != nil && (!r.Snapshot.valid() || r.Snapshot.Scope != r.Scope)) {
		return workleasev1.ErrInvalid
	}
	switch r.Operation {
	case PublishedThreadPage, ItemTexts:
		if ((r.Operation == PublishedThreadPage && r.ItemID == "") || (r.Operation == ItemTexts && workleasev1.ValidIDs(r.ItemID))) &&
			r.AfterOrd >= 0 && r.Limit > 0 && r.Limit <= workleasev1.MaxBatch && len(r.ItemIDs) == 0 &&
			r.FileID == "" && r.Text == nil {
			return nil
		}
	case TextFileAccess:
		if r.Text != nil && r.Text.valid() && r.Text.ContainerID == r.Scope.ContainerID &&
			workleasev1.ValidIDs(r.FileID) && optionalIDs(r.ItemID) && len(r.ItemIDs) == 0 && r.AfterOrd == 0 && r.Limit == 0 {
			return nil
		}
	case ReviewTextFacts, ReviewTextTitles:
		if (r.Operation == ReviewTextFacts && len(r.ItemIDs) == 0 || r.Operation == ReviewTextTitles &&
			r.Snapshot != nil && len(r.ItemIDs) > 0 && boundedIDs(r.ItemIDs)) &&
			r.ItemID == "" && r.Text == nil && r.FileID == "" && r.AfterOrd == 0 && r.Limit == 0 {
			return nil
		}
	}
	return workleasev1.ErrInvalid
}

// ReviewTitle carries one item title after current authorization of its goal.
type ReviewTitle struct {
	ItemID string `json:"itemId"`
	Title  string `json:"title"`
}

// ReadResponse echoes signed request identity and the common visible watermark. Its serialized form never exceeds
// workleasev1.MaxWireBytes: a page of texts ends before the requested limit once the next text would take it over the bound, and More
// says that texts follow it (the reader continues after the last Ord). One text alone always fits, as each of its parts is bounded.
type ReadResponse struct {
	wire.Header
	Issuer         string         `json:"issuer"`
	RequestDigest  string         `json:"requestDigest"`
	Snapshot       ReadSnapshot   `json:"snapshot"`
	Texts          *[]WorkText    `json:"texts,omitempty"`
	FileAllowed    *bool          `json:"fileAllowed,omitempty"`
	OwnerQuestions *int64         `json:"ownerQuestions,omitempty"`
	Titles         *[]ReviewTitle `json:"titles,omitempty"`
	More           bool           `json:"more,omitempty"`
}

// Validate checks the visibility version and bounded response union.
func (a ReadResponse) Validate() error {
	if a.Issuer != wire.ServiceMessenger || !workleasev1.ValidDigest(a.RequestDigest) || !a.Snapshot.valid() ||
		(a.More && a.Texts == nil) {
		return workleasev1.ErrInvalid
	}
	if raw, err := json.Marshal(a); err != nil || len(raw) > workleasev1.MaxWireBytes {
		return workleasev1.ErrInvalid
	}
	switch {
	case a.Texts != nil && a.FileAllowed == nil && a.OwnerQuestions == nil && a.Titles == nil:
		if *a.Texts == nil || len(*a.Texts) > workleasev1.MaxBatch {
			return workleasev1.ErrInvalid
		}
		var previous int64
		for _, t := range *a.Texts {
			if !t.validFor(a.Snapshot.Scope) || t.Ord <= previous || t.Ord > a.Snapshot.VisibleThrough {
				return workleasev1.ErrInvalid
			}
			previous = t.Ord
		}
		return nil
	case a.Texts == nil && a.FileAllowed != nil && a.OwnerQuestions == nil && a.Titles == nil:
		return nil
	case a.Texts == nil && a.FileAllowed == nil && a.OwnerQuestions != nil && a.Titles == nil:
		if *a.OwnerQuestions >= 0 {
			return nil
		}
	case a.Texts == nil && a.FileAllowed == nil && a.OwnerQuestions == nil && a.Titles != nil:
		if *a.Titles == nil || len(*a.Titles) > workleasev1.MaxBatch {
			return workleasev1.ErrInvalid
		}
		seen := make(map[string]struct{}, len(*a.Titles))
		for _, t := range *a.Titles {
			if _, exists := seen[t.ItemID]; exists || !workleasev1.ValidIDs(t.ItemID) ||
				!utf8.ValidString(t.Title) || utf8.RuneCountInString(t.Title) > MaxTitleRunes {
				return workleasev1.ErrInvalid
			}
			seen[t.ItemID] = struct{}{}
		}
		return nil
	}
	return workleasev1.ErrInvalid
}

// Matches enforces the request-specific page, file or review result after current ACL checks.
func (a ReadResponse) Matches(r ReadRequest) bool {
	digest, err := workleasev1.DigestOf(r)
	if err != nil || a.V != wire.Version || r.V != wire.Version || a.Validate() != nil || r.Validate() != nil ||
		a.RequestDigest != digest || a.Snapshot.Scope != r.Scope || (r.Snapshot != nil && a.Snapshot != *r.Snapshot) {
		return false
	}
	switch r.Operation {
	case PublishedThreadPage, ItemTexts:
		if a.Texts == nil || len(*a.Texts) > r.Limit {
			return false
		}
		for _, t := range *a.Texts {
			if t.Ord <= r.AfterOrd || (r.ItemID != "" && t.ItemID != r.ItemID) {
				return false
			}
		}
		return true
	case TextFileAccess:
		return a.FileAllowed != nil
	case ReviewTextFacts:
		return a.OwnerQuestions != nil
	case ReviewTextTitles:
		if a.Titles == nil {
			return false
		}
		for _, t := range *a.Titles {
			if !slices.Contains(r.ItemIDs, t.ItemID) {
				return false
			}
		}
		return true
	}
	return false
}
