// Package richtext is the single parser of formatted text (09 §12–§13): BreansMarkdown v1 through goldmark and
// BreansHTML v1 through a structural tokenizer, both into the checked tree of [conversation.Content], plus the one
// encoder of that tree for GraphQL. Messenger parses a message with it before it is stored; Core parses the texts of a
// work thread with it when it reads them (IMPL-070 B8), so both processes show one tree for one source and there is no
// second implementation. The package is pure: no storage, no transport, no side effects.
package richtext

import (
	"html"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/conversation"
)

// Parse turns a source in an explicit format into its checked tree
// (09 §12–§13): BreansMarkdown v1 through goldmark with the GFM table,
// strikethrough and task-list extensions; BreansHTML v1 through a
// structural tokenizer with an allowlist and fenced code. Plain text has no
// tree and returns nil. A refusal is a [conversation.ContentError] before
// anything is stored; the tree is validated by the domain grammar, so the
// renderer receives only known node kinds. Parsing has no side effects.
func Parse(format conversation.Format, source string) (*conversation.Content, error) {
	c, _, err := parseChecked(format, source)
	return c, err
}

// parseChecked is [Parse] that also returns the issues the parser found without refusing the source: a chart that does not
// pass the subset and stays a code block (a [conversation.WarningChartRefused] warning marks the tree).
func parseChecked(format conversation.Format, source string) (*conversation.Content, []Issue, error) {
	if !format.Rich() {
		return nil, nil, nil
	}
	if !utf8.ValidString(source) {
		return nil, nil, &conversation.ContentError{Reason: conversation.RejectInvalidUTF8}
	}
	if len(source) > conversation.MaxContentSourceBytes {
		return nil, nil, &conversation.ContentError{Reason: conversation.RejectTooLong}
	}
	var (
		c      conversation.Content
		issues []Issue
		err    error
	)
	if format == conversation.FormatMarkdown {
		c, issues = parseMarkdown(source)
	} else if c, err = parseHTML(source); err != nil {
		return nil, nil, err
	}
	c.Format, c.Policy = format, conversation.ContentPolicy
	if c.Blocks == nil {
		c.Blocks = []conversation.Node{}
	}
	if len(issues) > 0 {
		c.Warnings = append(c.Warnings, conversation.WarningChartRefused)
	}
	if err := c.Validate(); err != nil {
		return nil, nil, err
	}
	return &c, issues, nil
}

// decodeOnce decodes Markdown text exactly once: backslash escapes of ASCII
// punctuation and numeric/named character references, in one left-to-right
// pass, so "&amp;lt;" becomes "&lt;" and never "<" (09 §12 step 1). NUL
// becomes U+FFFD.
func decodeOnce(s string) string {
	if !strings.ContainsAny(s, "\\&\x00") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s) && isASCIIPunct(s[i+1]):
			b.WriteByte(s[i+1])
			i++
		case c == 0:
			b.WriteRune(utf8.RuneError)
		case c == '&':
			if r, n := characterReference(s[i:]); n > 0 {
				b.WriteString(r)
				i += n - 1
				continue
			}
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// characterReference decodes one "&...;" reference at the start of s and
// returns the text and the consumed length, or 0 when it is not one.
func characterReference(s string) (decoded string, consumed int) {
	end := strings.IndexByte(s, ';')
	if end < 2 || end > 33 {
		return "", 0
	}
	ref := s[1:end]
	if ref[0] == '#' {
		digits, base := ref[1:], 10
		if digits != "" && (digits[0] == 'x' || digits[0] == 'X') {
			digits, base = digits[1:], 16
		}
		if digits == "" || len(digits) > 7 {
			return "", 0
		}
		v, err := strconv.ParseInt(digits, base, 32)
		if err != nil {
			return "", 0
		}
		r := rune(v)
		if r == 0 || !utf8.ValidRune(r) {
			r = utf8.RuneError
		}
		return string(r), end + 1
	}
	for _, c := range ref {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return "", 0
		}
	}
	decoded = html.UnescapeString(s[:end+1])
	if decoded == s[:end+1] {
		return "", 0
	}
	return decoded, end + 1
}

func isASCIIPunct(c byte) bool {
	return (c >= '!' && c <= '/') || (c >= ':' && c <= '@') || (c >= '[' && c <= '`') || (c >= '{' && c <= '~')
}

// inlineBuilder appends inline nodes and merges adjacent text.
type inlineBuilder struct{ nodes []conversation.Node }

func (b *inlineBuilder) text(s string) {
	if s == "" {
		return
	}
	if n := len(b.nodes); n > 0 && b.nodes[n-1].Kind == conversation.NodeText {
		b.nodes[n-1].Text += s
		return
	}
	b.nodes = append(b.nodes, conversation.Node{Kind: conversation.NodeText, Text: s})
}

func (b *inlineBuilder) add(n conversation.Node) { b.nodes = append(b.nodes, n) }

// lineBreak adds a break; text lines are kept as written in a chat (09 §12).
func (b *inlineBuilder) lineBreak() { b.add(conversation.Node{Kind: conversation.NodeBreak}) }

// trimBreaks drops line breaks and blank text at both ends of a run.
func trimBreaks(nodes []conversation.Node) []conversation.Node {
	blank := func(n conversation.Node) bool {
		return n.Kind == conversation.NodeBreak || (n.Kind == conversation.NodeText && strings.TrimSpace(n.Text) == "")
	}
	for len(nodes) > 0 && blank(nodes[0]) {
		nodes = nodes[1:]
	}
	for len(nodes) > 0 && blank(nodes[len(nodes)-1]) {
		nodes = nodes[:len(nodes)-1]
	}
	return nodes
}
