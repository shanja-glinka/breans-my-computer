package richtext

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/conversation"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/thread"
)

// Issue is one thing in a markdown source that an author or an agent has to fix, with its place. A chart that fails the
// check is not an error of the message — it stays a code block — but it is an issue, because the author meant a chart.
type Issue struct {
	// Code is a reason of the chart check (json, too_large, mark, data, field, type, value, unsupported, reserved,
	// too_many_points, too_many_series, too_many_charts, ...) or a refusal of the whole source (the conversation.Reject* codes).
	Code string
	// Path is the JSON path of the place inside the chart, such as "encoding.y.field"; empty for the whole chart or source. For a
	// refusal of the whole source it is the place the refusal names ("callout title", "cells", "charts"), when it names one.
	Path string
	// Line is the 1-based line of the source where the chart fence starts; 0 for a refusal of the whole source.
	Line int
	// Chart is the 1-based number of the chart fence among the chart fences of the source; 0 for the whole source.
	Chart int
}

// Report is the answer of [Check]: what a message of this source would be, as a tool for an agent needs it before it sends
// (the rich_check tool of IMPL-078, D-183 item 9).
type Report struct {
	// Issues lists every reason, in the order of the source; empty when the source is clean.
	Issues []Issue
	// Rejection is the code of a refusal of the whole source (the message would not be stored); "" when it is accepted.
	Rejection string
	// Charts is how many charts the message draws, the others being code blocks.
	Charts int
	// Usage is what the tree spends of the bounds of a message; zero after a refusal.
	Usage conversation.ContentUsage
	// PlainText is the plain projection that is stored with the message (search, copy text); "" after a refusal.
	PlainText string
	// NotificationText is how a notification reads the message: the preview words, every spoiler as the mask; "" after a refusal.
	NotificationText string
	// PreviewText is how a row of a list reads the message: the words of its structured preview, cut as a row cuts them; "" after a refusal.
	PreviewText string
}

// Check parses a markdown source exactly as a message is parsed and reports what is wrong with it, without storing or
// sending anything. A chart that does not pass the subset is named with the JSON path of the field and its line, so the agent
// can correct it and check again.
func Check(source string) Report {
	c, issues, err := parseChecked(conversation.FormatMarkdown, source)
	if err != nil {
		code, place := conversation.RejectTooComplex, ""
		if rejected, ok := errors.AsType[*conversation.ContentError](err); ok {
			code, place = rejected.Reason, rejected.Detail
		}
		// The detail of a refusal ("callout title", "cells", "charts") names the place, as the path of a chart reason does.
		return Report{Rejection: code, Issues: []Issue{{Code: code, Path: place}}}
	}
	usage := c.Usage()
	return Report{Issues: issues, Charts: usage.Charts, Usage: usage, PlainText: c.PlainText(), NotificationText: c.PreviewPlainText(), PreviewText: previewWords(c)}
}

// previewWords is the text of the runs of the preview of a row, as the row reads it.
func previewWords(c *conversation.Content) string {
	var b strings.Builder
	for _, run := range c.PreviewSegments(conversation.PreviewRunes) {
		b.WriteString(run.Text)
	}
	return b.String()
}

// NotificationText is the text a notification, a toast or a system notice may show for a markdown source: the words of its
// preview (a table as «Таблица N×M», a chart by its title), every spoiler as the mask of six braille dots (D-183 item 3, 09 §3.6).
// A source the parser refuses is not shown as written: its spoilers are masked by hand, so a secret never leaves in a notice.
func NotificationText(source string) string {
	c, err := Parse(conversation.FormatMarkdown, source)
	if err != nil || c == nil {
		return maskSpoilers(source)
	}
	return c.PreviewPlainText()
}

// ThreadExcerpt is what the card of a thread in a feed shows of its request: the plain projection with every spoiler as the mask of
// six dots, cut to limit runes, and the same text as runs with each spoiler apart (D-183 item 3), for a client that draws it as
// particles. The runs are nil when the source is refused: the card then shows the text, masked by hand as for a notice, and a
// spoiler is never shown as written. The runs carry the words of a spoiler, as the previewSegments of a message do, and never
// reach a place that is not a list row.
func ThreadExcerpt(source string, limit int) (string, []thread.ExcerptSegment) {
	c, err := Parse(conversation.FormatMarkdown, source)
	if err != nil || c == nil {
		excerpt, _ := conversation.CutRunes(maskSpoilers(source), limit)
		return excerpt, nil
	}
	excerpt, _ := conversation.CutRunes(c.PlainText(), limit)
	runs := c.PreviewSegments(limit)
	segments := make([]thread.ExcerptSegment, 0, len(runs))
	for _, r := range runs {
		segments = append(segments, thread.ExcerptSegment{Text: r.Text, Spoiler: r.Spoiler})
	}
	return excerpt, segments
}

// MaskSpoilers is the line of a title, a heading or any text that is not markdown with every closed "||...||" shown as the mask of six
// braille dots; the rest of the line is as written. A place that holds a one-line copy of what a person wrote (the title of a notice)
// uses it, so an old line made before spoilers existed does not show a secret now (D-183 item 3, review IMPL-078 F03). No parser reads
// such a line, so there is nothing to disagree with; a source the parser refuses is not read this way but by [maskSpoilers].
//
// It reads the marks as the parser does (extension.go): a mark is two bars, the opener is followed by a non-space character and the
// closer follows one, and a closer takes the nearest opener before it. A longer run is read as pairs of marks, so a line the parser would
// leave alone may be hidden more than the parser hides it, never less. A closer that touches its opener (an empty pair "||||") is passed
// over, and a mark that is no opener and no closer ("|| stray") never joins the next mark into a pair.
func MaskSpoilers(line string) string {
	var b strings.Builder
	opener := -1 // the byte offset of the nearest open mark, or -1
	copied := 0  // the line before this offset is written
	for i := 0; i+1 < len(line); {
		if line[i] != '|' || line[i+1] != '|' {
			i++
			continue
		}
		end := i + 2
		canOpen := end < len(line) && !startsWithSpace(line[end:])
		canClose := i > 0 && !endsWithSpace(line[:i])
		if canClose && opener >= 0 && opener+2 < i {
			b.WriteString(line[copied:opener])
			b.WriteString(conversation.SpoilerMask)
			copied = end
			opener = -1
		} else if canOpen {
			opener = i
		}
		i = end
	}
	b.WriteString(line[copied:])
	return b.String()
}

// maskSpoilers is the safe projection of a source the parser refused and so does not read: the
// text before the first "||" as written, then the mask of six braille dots, and nothing more. Which marks pair up is not worked out here:
// the parser has its own rules for runs of bars, quotes and spaces, and any pairing made by hand can disagree with it and show a word the
// parser would hide (review IMPL-078 F02, rounds 1 to 3). So a mark of any kind hides the rest, and a source without "||" is unchanged.
func maskSpoilers(source string) string {
	before, _, found := strings.Cut(source, "||")
	if !found {
		return source
	}
	return before + conversation.SpoilerMask
}

func startsWithSpace(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return unicode.IsSpace(r)
}

func endsWithSpace(s string) bool {
	r, _ := utf8.DecodeLastRuneInString(s)
	return unicode.IsSpace(r)
}
