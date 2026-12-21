package thread

import (
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/media"
)

// Visibility is the audience of a thread. Public threads are readable by
// every approved user; private threads only by their participants.
type Visibility string

// Thread audiences.
const (
	VisibilityPublic  Visibility = "public"
	VisibilityPrivate Visibility = "private"
)

// ParseVisibility converts a stored or client-supplied string into a
// Visibility and rejects unknown values with a validation error.
func ParseVisibility(raw string) (Visibility, error) {
	switch v := Visibility(raw); v {
	case VisibilityPublic, VisibilityPrivate:
		return v, nil
	default:
		return "", newValidationError("visibility", fmt.Sprintf("unknown value %q", raw))
	}
}

// TitleState tells whether the ambient has named the thread (D-43): the
// name is still being chosen, was stored, or could not be chosen and may
// be requested again. A thread is readable in every state; without a name
// the request text stands in.
type TitleState string

// Title states.
const (
	TitlePending TitleState = "pending"
	TitleNamed   TitleState = "named"
	TitleFailed  TitleState = "failed"
)

// ParseTitleState converts a stored string into a TitleState and rejects
// unknown values with a validation error.
func ParseTitleState(raw string) (TitleState, error) {
	switch s := TitleState(raw); s {
	case TitlePending, TitleNamed, TitleFailed:
		return s, nil
	default:
		return "", newValidationError("titleState", fmt.Sprintf("unknown value %q", raw))
	}
}

// Limits on user-supplied and ambient-supplied text.
const (
	// MaxTitleLength bounds a thread title in runes; a longer name chosen by
	// the ambient is cut by [NormalizeTitle].
	MaxTitleLength = 80

	// MaxRequestLength bounds the request text of a thread in runes (D-43:
	// a full specification is allowed).
	MaxRequestLength = 50000

	// MaxTextLength bounds a reply text in runes.
	MaxTextLength = 4000

	// ExcerptLength is how many runes of the request text a feed card shows.
	ExcerptLength = 160
)

// Thread is a discussion opened by a person or, with Kind [KindInfo], an
// information thread of the system publisher (D-67). Its first message is
// the request (kind request); MessageCount counts only the reply messages
// of the discussion. Title is "" until the ambient names the thread;
// TitleState says where naming stands. Version starts at 1 and grows by one
// on every stored change; realtime events carry it as an informational
// counter.
type Thread struct {
	ID              string
	Kind            Kind
	AuthorID        string
	Title           string
	TitleState      TitleState
	Visibility      Visibility
	MessageCount    int
	LastActivityAt  time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
	Version         int64
	Status          Status
	DeletedAt       *time.Time
	ManualTitle     bool
	DiscussionEpoch int64
}

// New creates a thread for authorID without a title: naming is pending
// until the ambient answers (D-43). It returns a validation error for empty
// identifiers or an unknown visibility.
func New(id, authorID string, visibility Visibility, now time.Time) (Thread, error) {
	if strings.TrimSpace(id) == "" {
		return Thread{}, newValidationError("id", "must not be empty")
	}
	if strings.TrimSpace(authorID) == "" {
		return Thread{}, newValidationError("authorId", "must not be empty")
	}
	if _, err := ParseVisibility(string(visibility)); err != nil {
		return Thread{}, err
	}
	return Thread{
		ID:             id,
		Kind:           KindDiscussion,
		AuthorID:       authorID,
		TitleState:     TitlePending,
		Status:         StatusOpen,
		Visibility:     visibility,
		LastActivityAt: now,
		CreatedAt:      now,
		UpdatedAt:      now,
		Version:        1,
	}, nil
}

// NormalizeTitle turns a name chosen by the ambient into the stored form:
// one line (runs of whitespace and line breaks collapse to one space),
// without surrounding quotes, trimmed and cut to [MaxTitleLength] runes. It
// returns a validation error when nothing readable remains.
func NormalizeTitle(raw string) (string, error) {
	title := strings.Join(strings.Fields(raw), " ")
	title = strings.TrimFunc(title, isQuoteOrSpace)
	if title == "" {
		return "", newValidationError("title", "must not be empty")
	}
	if runes := []rune(title); len(runes) > MaxTitleLength {
		title = strings.TrimSpace(string(runes[:MaxTitleLength]))
	}
	return title, nil
}

// isQuoteOrSpace reports whether r is a quotation mark or whitespace that
// [NormalizeTitle] strips from the edges of a title.
func isQuoteOrSpace(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune("\"'«»„“”‘’`", r)
}

// HasTitle reports whether the thread carries a stored name.
func (t Thread) HasTitle() bool {
	return t.TitleState == TitleNamed && t.Title != ""
}

// IsAuthor reports whether userID opened the thread.
func (t Thread) IsAuthor(userID string) bool {
	return t.AuthorID == userID
}

// IsPublic reports whether every approved user may read the thread.
func (t Thread) IsPublic() bool {
	return t.Visibility == VisibilityPublic
}

// Excerpt returns the first [ExcerptLength] runes of text for feed cards.
func Excerpt(text string) string {
	if utf8.RuneCountInString(text) <= ExcerptLength {
		return text
	}
	runes := []rune(text)
	return string(runes[:ExcerptLength])
}

// ParticipantRole is why a person belongs to a thread.
type ParticipantRole string

// Participant roles.
const (
	// RoleAuthor is the person who opened the thread.
	RoleAuthor ParticipantRole = "author"

	// RoleMember is a person admitted to a thread; it is stored for future
	// invitation rules and is not granted by any scenario yet.
	RoleMember ParticipantRole = "member"
)

// Participant is a person who belongs to a thread. Participation is what
// grants access to a private thread and what the "mine" feed scope lists.
type Participant struct {
	ThreadID string
	UserID   string
	Role     ParticipantRole
	AddedAt  time.Time
}

// Author is the public projection of who wrote something: a person, an
// agent or the publisher of an information thread; for an agent
// DisplayName is its catalogue name. Badge is "agent" for a publisher
// author quoting an agent and "" otherwise. AvatarURL is the
// picture the identity provider supplied (or the agent's picture);
// AvatarMediaID names the uploaded profile picture of a person, which takes
// precedence when set (IMPL-008). The transport turns it into a URL.
type Author struct {
	ID            string
	Kind          AuthorKind
	DisplayName   string
	AvatarURL     string
	AvatarMediaID string
	Badge         string
}

// ExcerptSegment is one run of the excerpt of a thread card: text, and whether the reader must see it hidden (a spoiler, D-183
// item 3). The text of a spoiler is the real text so a client can size and reveal it; a place that cannot hide it shows the mask.
type ExcerptSegment struct {
	// Text is the run; a spoiler run keeps its text on one line.
	Text string
	// Spoiler reports a run hidden until the reader touches it.
	Spoiler bool
}

// Summary is the read model of a thread for lists and detail pages: the
// thread, its author, an excerpt of the request, the cover and two
// viewer-independent or viewer-dependent flags. Cover is the newest image
// attached to any message of the thread that has a thumbnail (nil when
// there is none): the feed shows its thumbnail (D-24, D-44). HasAgents is
// true when an enabled agent takes part or any agent message exists;
// IsMine is true when the viewer is a participant. Publication describes an
// information thread in its section and is nil on a discussion. ChangeSeq is
// the thread journal number (threads.last_change_seq, IMPL-063) read with the
// row; the feed page hash folds it (A-5).
type Summary struct {
	TitleBasisChanged bool
	RequestDeleted    bool
	Thread
	Publication *Publication
	Excerpt     string
	// ExcerptSegments is Excerpt as runs with each spoiler apart, for a client that draws a spoiler as particles; nil when
	// the request has no tree (an information thread, a refused text) and the card shows Excerpt.
	ExcerptSegments    []ExcerptSegment
	Author             Author
	Cover              *media.Media
	HasAgents          bool
	IsMine             bool
	NotificationsMuted bool
	ChangeSeq          int64
}

// Cursor is a keyset position in a list ordered by (time desc, id desc).
// Feed pages use LastActivityAt, discussion pages use CreatedAt.
type Cursor struct {
	At time.Time
	ID string
}
