package conversation

import (
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Reaction limits (UI-PAGE-06, owner's change of 30 September): any
// single Unicode emoji; one reaction of a person per message (a new one
// replaces it, as Telegram without Premium); at most MaxDistinctReactions
// different emoji on one message.
const (
	MaxDistinctReactions = 20
	maxEmojiBytes        = 64
)

// ValidReaction reports whether s is exactly one emoji: a pictographic
// base (with FE0F for text-default symbols) optionally skin-toned and
// ZWJ-joined, a flag of two regional indicators, a keycap or a subdivision
// tag sequence.
func ValidReaction(s string) bool {
	if s == "" || len(s) > maxEmojiBytes || !utf8.ValidString(s) {
		return false
	}
	rs := []rune(s)
	switch {
	case len(rs) == 2 && regional(rs[0]) && regional(rs[1]):
		return true
	case isKeycap(rs):
		return true
	case rs[0] == 0x1F3F4 && len(rs) > 2 && rs[len(rs)-1] == 0xE007F:
		for _, r := range rs[1 : len(rs)-1] {
			if r < 0xE0020 || r > 0xE007E {
				return false
			}
		}
		return true
	}
	elements := 0
	for i := 0; i < len(rs); {
		if elements > 0 {
			if rs[i] != 0x200D || i+1 >= len(rs) {
				return false
			}
			i++
		}
		base := rs[i]
		if !pictographic(base) {
			return false
		}
		i++
		presented := emojiPresentation(base)
		if i < len(rs) && rs[i] == 0xFE0F {
			presented = true
			i++
		}
		if i < len(rs) && rs[i] >= 0x1F3FB && rs[i] <= 0x1F3FF {
			presented = true
			i++
		}
		if !presented {
			return false
		}
		elements++
		if elements > 10 {
			return false
		}
	}
	return elements > 0
}

func regional(r rune) bool { return r >= 0x1F1E6 && r <= 0x1F1FF }

func isKeycap(rs []rune) bool {
	if len(rs) < 2 || len(rs) > 3 || !strings.ContainsRune("0123456789#*", rs[0]) || rs[len(rs)-1] != 0x20E3 {
		return false
	}
	return len(rs) == 2 || rs[1] == 0xFE0F
}

// pictographic approximates Extended_Pictographic (Unicode 15.1 emoji
// data), excluding regional indicators and skin-tone modifiers.
func pictographic(r rune) bool {
	switch {
	case regional(r), r >= 0x1F3FB && r <= 0x1F3FF:
		return false
	case r >= 0x1F000 && r <= 0x1FAFF, r >= 0x1FC00 && r <= 0x1FFFD:
		return true
	}
	return inRanges(r, [][2]rune{
		{0x00A9, 0x00A9},
		{0x00AE, 0x00AE},
		{0x203C, 0x203C},
		{0x2049, 0x2049},
		{0x2122, 0x2122},
		{0x2139, 0x2139},
		{0x2194, 0x2199},
		{0x21A9, 0x21AA},
		{0x231A, 0x231B},
		{0x2328, 0x2328},
		{0x2388, 0x2388},
		{0x23CF, 0x23CF},
		{0x23E9, 0x23F3},
		{0x23F8, 0x23FA},
		{0x24C2, 0x24C2},
		{0x25AA, 0x25AB},
		{0x25B6, 0x25B6},
		{0x25C0, 0x25C0},
		{0x25FB, 0x25FE},
		{0x2600, 0x27BF},
		{0x2934, 0x2935},
		{0x2B05, 0x2B07},
		{0x2B1B, 0x2B1C},
		{0x2B50, 0x2B50},
		{0x2B55, 0x2B55},
		{0x3030, 0x3030},
		{0x303D, 0x303D},
		{0x3297, 0x3297},
		{0x3299, 0x3299},
	})
}

// emojiPresentation reports characters shown as emoji without FE0F: the
// supplementary planes and the BMP Emoji_Presentation set.
func emojiPresentation(r rune) bool {
	if r >= 0x1F000 {
		return true
	}
	return inRanges(r, [][2]rune{
		{0x231A, 0x231B},
		{0x23E9, 0x23EC},
		{0x23F0, 0x23F0},
		{0x23F3, 0x23F3},
		{0x25FD, 0x25FE},
		{0x2614, 0x2615},
		{0x2648, 0x2653},
		{0x267F, 0x267F},
		{0x2693, 0x2693},
		{0x26A1, 0x26A1},
		{0x26AA, 0x26AB},
		{0x26BD, 0x26BE},
		{0x26C4, 0x26C5},
		{0x26CE, 0x26CE},
		{0x26D4, 0x26D4},
		{0x26EA, 0x26EA},
		{0x26F2, 0x26F3},
		{0x26F5, 0x26F5},
		{0x26FA, 0x26FA},
		{0x26FD, 0x26FD},
		{0x2705, 0x2705},
		{0x270A, 0x270B},
		{0x2728, 0x2728},
		{0x274C, 0x274C},
		{0x274E, 0x274E},
		{0x2753, 0x2755},
		{0x2757, 0x2757},
		{0x2795, 0x2797},
		{0x27B0, 0x27B0},
		{0x27BF, 0x27BF},
		{0x2B1B, 0x2B1C},
		{0x2B50, 0x2B50},
		{0x2B55, 0x2B55},
	})
}

func inRanges(r rune, ranges [][2]rune) bool {
	for _, rg := range ranges {
		if r >= rg[0] && r <= rg[1] {
			return true
		}
	}
	return false
}

// Attachment preview kinds.
const (
	AttachmentImage    = "image"
	AttachmentVideo    = "video"
	AttachmentAudio    = "audio"
	AttachmentDocument = "document"
	AttachmentPDF      = "pdf"
	AttachmentArchive  = "archive"
	AttachmentOther    = "other"
)

// PreviewKind classifies an attachment for list previews by MIME type,
// then by file extension.
func PreviewKind(mimeType, fileName string) string {
	mimeType = strings.ToLower(mimeType)
	ext := strings.ToLower(fileName)
	if i := strings.LastIndexByte(ext, '.'); i >= 0 {
		ext = ext[i+1:]
	} else {
		ext = ""
	}
	switch {
	case strings.HasPrefix(mimeType, "image/"):
		return AttachmentImage
	case strings.HasPrefix(mimeType, "video/"):
		return AttachmentVideo
	case strings.HasPrefix(mimeType, "audio/"):
		return AttachmentAudio
	case mimeType == "application/pdf" || ext == "pdf":
		return AttachmentPDF
	case strings.Contains(mimeType, "zip") || strings.Contains(mimeType, "compressed") || strings.Contains(mimeType, "x-tar") ||
		slices.Contains([]string{"zip", "rar", "7z", "tar", "gz", "tgz", "bz2", "xz"}, ext):
		return AttachmentArchive
	case strings.HasPrefix(mimeType, "text/") || strings.Contains(mimeType, "document") || strings.Contains(mimeType, "msword") ||
		strings.Contains(mimeType, "spreadsheet") || strings.Contains(mimeType, "presentation") ||
		slices.Contains([]string{"doc", "docx", "odt", "rtf", "txt", "md", "xls", "xlsx", "csv", "ppt", "pptx", "fig"}, ext):
		return AttachmentDocument
	default:
		return AttachmentOther
	}
}

// Reaction is the aggregate of one emoji on one message for a viewer. Agents names the agents of the conversation among its holders
// (D-188 item 6); people stay a count.
type Reaction struct {
	Emoji  string
	Count  int
	Mine   bool
	Agents []ReactionAgent
}

// ReactionAgent is an agent that holds a reaction.
type ReactionAgent struct {
	ID   string
	Name string
}

// Report reasons.
const (
	ReportSpam    = "spam"
	ReportAbuse   = "abuse"
	ReportIllegal = "illegal"
	ReportOther   = "other"
)

// MaxReportComment bounds a report comment.
const MaxReportComment = 1000

// Report is a moderation report with the text snapshot at report time;
// only administrators read reports, the author never sees them.
type Report struct {
	ID             string
	MessageID      string
	ConversationID string
	ReporterID     string
	AuthorID       string
	AuthorKind     MemberKind
	Reason         string
	Comment        string
	TextSnapshot   *string
	CreatedAt      time.Time
}

// Settings are one person's personal settings of a conversation; they
// never affect other members (UI-PAGE-06).
type Settings struct {
	ConversationID string
	PersonID       string
	Muted          bool
	PinnedAt       *time.Time
	MarkedUnread   bool
	// ClearedThrough hides history up to this position for this person
	// ("delete for me").
	ClearedThrough int64
}

// System folder keys; "all" cannot be hidden or deleted.
const (
	FolderAll      = "all"
	FolderPersonal = "personal"
	FolderGroup    = "group"
	FolderAgent    = "agent"
)

// MaxFolderTitle bounds a folder title in runes; MaxFolders bounds
// user folders of one person.
const (
	MaxFolderTitle = 32
	MaxFolders     = 20
)

// Folder is a personal conversation tab: manual items plus automatic
// kinds. System folders are materialized per person.
type Folder struct {
	ID              string
	OwnerID         string
	SystemKey       string
	Title           string
	Position        int
	Hidden          bool
	AutoKinds       []string
	ClientRequestID string
	Version         int64
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// SystemFolders are the default tabs in order.
func SystemFolders() []Folder {
	return []Folder{
		{SystemKey: FolderAll, Title: "Все", Position: 0},
		{SystemKey: FolderPersonal, Title: "Личные", Position: 1, AutoKinds: []string{ClassPersonal}},
		{SystemKey: FolderGroup, Title: "Группы", Position: 2, AutoKinds: []string{ClassGroup}},
		{SystemKey: FolderAgent, Title: "Агенты", Position: 3, AutoKinds: []string{ClassAgent}},
	}
}

// NormalizeFolderTitle trims and validates a folder title.
func NormalizeFolderTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if title == "" || utf8.RuneCountInString(title) > MaxFolderTitle {
		return "", Invalid("folder title must be 1..32 characters")
	}
	return title, nil
}

// ValidAutoKinds checks automatic folder kinds.
func ValidAutoKinds(kinds []string) error {
	for _, k := range kinds {
		if k != ClassPersonal && k != ClassGroup && k != ClassAgent {
			return Invalid("unknown folder kind")
		}
	}
	return nil
}

// MaxRanges bounds highlighted ranges of one search hit.
const MaxRanges = 20

// TextRange is a highlighted range of a search hit in UTF-16 code units,
// the unit of JavaScript strings.
type TextRange struct{ Start, Length int }

// MatchRanges returns case-insensitive ranges of query in text, in UTF-16
// code units, at most [MaxRanges].
func MatchRanges(text, query string) []TextRange {
	fold := func(s string) []rune {
		rs := []rune(s)
		for i, r := range rs {
			rs[i] = unicode.ToLower(r)
		}
		return rs
	}
	t, q := fold(text), fold(query)
	var out []TextRange
	if len(q) == 0 {
		return out
	}
	offset := 0 // UTF-16 units before t[i]
	for i := 0; i+len(q) <= len(t) && len(out) < MaxRanges; {
		if slices.Equal(t[i:i+len(q)], q) {
			length := UTF16Len(string([]rune(text)[i : i+len(q)]))
			out = append(out, TextRange{Start: offset, Length: length})
			offset += length
			i += len(q)
			continue
		}
		offset += utf16.RuneLen(t[i])
		i++
	}
	return out
}

// UTF16Len is the length of s in UTF-16 code units.
func UTF16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}
