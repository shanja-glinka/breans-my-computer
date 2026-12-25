package thread

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// Kind tells an ordinary discussion from an information thread of the
// "About the product" section (D-67).
type Kind string

// Thread kinds.
const (
	// KindDiscussion is a thread opened by a person; every rule of the
	// discussion slice applies to it.
	KindDiscussion Kind = "discussion"

	// KindInfo is an official publication of the system publisher: readable
	// by guests and every signed-in person, written only by migrations and
	// never by the API (no replies, management, agents or ambient).
	KindInfo Kind = "info"
)

// ParseKind converts a stored string into a Kind and rejects unknown values
// with a validation error.
func ParseKind(raw string) (Kind, error) {
	switch k := Kind(raw); k {
	case KindDiscussion, KindInfo:
		return k, nil
	default:
		return "", newValidationError("kind", fmt.Sprintf("unknown value %q", raw))
	}
}

// IsInfo reports whether t is an information thread (D-67).
func (t Thread) IsInfo() bool {
	return t.Kind == KindInfo
}

// Section is the tab of the "About the product" section an information
// thread belongs to.
type Section string

// Sections of "About the product".
const (
	SectionProduct    Section = "product"
	SectionDevelopers Section = "developers"
	SectionDocuments  Section = "documents"
)

// Sections lists every section in display order.
func Sections() []Section {
	return []Section{SectionProduct, SectionDevelopers, SectionDocuments}
}

// ParseSection converts a client-supplied or stored string into a Section.
// An unknown value is [ErrSectionNotFound], so that the transport answers
// 404 for a section that does not exist.
func ParseSection(raw string) (Section, error) {
	switch s := Section(raw); s {
	case SectionProduct, SectionDevelopers, SectionDocuments:
		return s, nil
	default:
		return "", ErrSectionNotFound
	}
}

// Publication is how an information thread is presented in its section:
// its slug, position, subscription channel, icon key and tone from the
// closed sets of the frontend, byline, category label and the optional
// release version (product releases), revision label (documents) and footer
// notice. Channel is "" for a publication nobody subscribes to (documents,
// D-68). Rank and Order are its keys in the section order (see
// [RankedCursor]). It is nil on a discussion.
type Publication struct {
	Section        Section
	Slug           string
	Channel        string
	Icon           string
	IconTone       string
	Byline         string
	CategoryLabel  string
	ReleaseVersion string
	RevisionLabel  string
	FooterNotice   string
	Rank           int
	Order          int
}

// CursorOf returns the keyset position of s in its section list.
func CursorOf(s Summary) RankedCursor {
	c := RankedCursor{At: s.CreatedAt, ID: s.ID}
	if s.Publication != nil {
		c.Rank, c.Order = s.Publication.Rank, s.Publication.Order
	}
	return c
}

// BlockKind is the function of a block attached to an information thread.
type BlockKind string

// Block kinds.
const (
	// BlockAction is a button: open, download or copy a link.
	BlockAction BlockKind = "action"
	// BlockRelated links another information thread of the same section.
	BlockRelated BlockKind = "related"
	// BlockImage is an illustration of a message: a static file with its size.
	BlockImage BlockKind = "image"
)

// Block is a functional element of an information thread written by a
// migration (D-67): an action button, a link to a related publication or an
// illustration. MessageID is "" for a block of the whole thread. Href is a
// site path, an https URL or a plain editorial mailto action; Width
// and Height are 0 when unknown. Target
// describes the linked thread of a related block and is nil otherwise.
type Block struct {
	ID             string
	ThreadID       string
	MessageID      string
	Position       int
	Kind           BlockKind
	Variant        string
	Icon           string
	Label          string
	Href           string
	Action         string
	TargetThreadID string
	Width          int
	Height         int
	Target         *BlockTarget
}

// BlockTarget is the information thread a related block links: its title
// and the icon key and tone of its section row.
type BlockTarget struct {
	ID       string
	Title    string
	Icon     string
	IconTone string
}

// Published reports whether the block is shown to readers: an action
// without an allowed link does nothing and is never published. The published
// email recipient is allowed only as an open action, without headers, queries,
// fragments or encoded characters; publication does not confirm delivery.
func (b Block) Published() bool {
	if b.Kind == BlockRelated {
		return true
	}
	if strings.HasPrefix(b.Href, "mailto:") {
		return b.Kind == BlockAction && b.Action == "open" && validInfoMailto(b.Href)
	}
	if b.Kind != BlockAction && b.Kind != BlockImage {
		return true
	}
	return validBlockHref(b.Href)
}

// validInfoMailto accepts one bounded plain ASCII address. Keep this lexical
// rule aligned with the frontend publication-link owner and info_blocks CHECK.
func validInfoMailto(href string) bool {
	const pattern = `^mailto:[A-Za-z0-9]+([._+-][A-Za-z0-9]+)*@[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)+$`
	if len(href) > 261 {
		return false
	}
	recipient := strings.TrimPrefix(href, "mailto:")
	local, _, _ := strings.Cut(recipient, "@")
	if len(local) > 64 {
		return false
	}
	valid, err := regexp.MatchString(pattern, href)
	return err == nil && valid
}

// validBlockHref mirrors the publication-link allowlist, without normalizing
// characters that a browser could interpret as another target.
func validBlockHref(href string) bool {
	if href == "" {
		return false
	}
	for _, r := range href {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '\\' {
			return false
		}
	}
	if strings.HasPrefix(href, "/") && !strings.HasPrefix(href, "//") {
		return true
	}
	parsed, err := url.Parse(href)
	return err == nil && parsed.Scheme == "https" && parsed.Host != ""
}

// PublishedBlocks keeps the blocks readers may see, in the given order.
func PublishedBlocks(blocks []Block) []Block {
	out := make([]Block, 0, len(blocks))
	for _, b := range blocks {
		if b.Published() {
			out = append(out, b)
		}
	}
	return out
}

// Release names the current product release: the newest product thread
// that carries a release version.
type Release struct {
	ThreadID string
	Version  string
}

// SectionCount is how many information threads a section holds.
type SectionCount struct {
	Section Section
	Count   int
}

// PendingPublication is a message of an information thread whose channel
// subscribers were not told about it yet (D-68). ThreadDeleted is true when
// the thread was removed since and Channel is "" for a thread without a
// channel; such a message is marked without notices.
type PendingPublication struct {
	// AuthorID names the display publisher in info_authors, as messages.author_id does.
	AuthorID      string
	MessageID     string
	ThreadID      string
	ThreadTitle   string
	ThreadDeleted bool
	Channel       string
	Text          string
	CreatedAt     time.Time
}

// RankedCursor is a keyset position in a section list ordered by (Rank asc,
// Order asc, At desc, ID desc): the product overview by position above the
// releases, the releases newest first, other sections by position.
type RankedCursor struct {
	Rank  int
	Order int
	At    time.Time
	ID    string
}

// PlainText strips the markup of an information message ("## " headings,
// "- " list items and **bold**) and joins its lines with single spaces,
// which is what a feed excerpt or a notice body shows. Of the blocks a
// publication may carry since D-206 it keeps only words: a fenced block (a
// chart is JSON, not prose) is left out, a table row gives its cells, the
// rule under a table header and the mark of a callout are dropped.
func PlainText(rich string) string {
	lines := strings.Split(rich, "\n")
	out := make([]string, 0, len(lines))
	fenced := false
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		line = strings.TrimSpace(strings.TrimPrefix(line, ">"))
		if strings.HasPrefix(line, "[!") {
			if end := strings.Index(line, "]"); end > 0 {
				line = strings.TrimLeft(line[end+1:], "+-")
			}
		}
		if strings.HasPrefix(line, "|") {
			if strings.Trim(line, "|-: ") == "" {
				continue
			}
			line = strings.Join(strings.Fields(strings.ReplaceAll(line, "|", " ")), " ")
		}
		line = strings.TrimSpace(line)
		line = strings.TrimPrefix(line, "## ")
		line = strings.TrimPrefix(line, "- ")
		line = strings.ReplaceAll(line, "**", "")
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return strings.Join(out, " ")
}

// ExcerptOf returns the feed excerpt of a thread of kind k: the opening of
// the request text; for an information thread the opening of its first
// ordinary paragraph ([LeadParagraph]).
func ExcerptOf(k Kind, text string) string {
	if k == KindInfo {
		text = LeadParagraph(text)
	}
	return Excerpt(text)
}

// LeadParagraph returns the first ordinary paragraph of a rich-lite text
// without markup: paragraphs are separated by blank lines, "## " headings
// and "- " list items are skipped and **bold** loses its asterisks; the
// remaining lines of the paragraph are joined with single spaces. A text
// made only of headings and lists falls back to [PlainText] of the whole
// text, so an excerpt is never empty while the text is not.
func LeadParagraph(rich string) string {
	var paragraph []string
	flush := func() string {
		text := strings.Join(paragraph, " ")
		paragraph = paragraph[:0]
		return text
	}
	for line := range strings.SplitSeq(rich+"\n", "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
			if text := flush(); text != "" {
				return text
			}
		case strings.HasPrefix(line, "## "), strings.HasPrefix(line, "- "):
		default:
			paragraph = append(paragraph, strings.TrimSpace(strings.ReplaceAll(line, "**", "")))
		}
	}
	return PlainText(rich)
}
