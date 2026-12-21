package conversation

import (
	"crypto/sha256"
	"encoding/binary"
	"net/url"
	"strings"
	"unicode/utf8"
)

// Format is the explicit format of a message body (08 §10, 09 §11). It is
// never guessed from the text: a message without a format — every message
// stored before the format existed and every old command — is plain.
type Format string

// Message formats.
const (
	FormatPlain    Format = "plain"
	FormatMarkdown Format = "markdown"
	FormatHTML     Format = "html"
)

// Rich reports a format with a parsed content tree.
func (f Format) Rich() bool { return f == FormatMarkdown || f == FormatHTML }

// ParseFormat reads a stored or transported format; empty is legacy plain.
func ParseFormat(s string) (Format, error) {
	switch Format(s) {
	case "", FormatPlain:
		return FormatPlain, nil
	case FormatMarkdown, FormatHTML:
		return Format(s), nil
	}
	return "", Invalid("format must be plain, markdown or html")
}

// Product dialect names and the parser/security policy version (09 §12).
// They are Breans names, not a certification of CommonMark or HTML.
const (
	DialectMarkdown = "breans-markdown-1"
	DialectHTML     = "breans-html-1"
	// ContentPolicy is the version of the parser and allowlist that built a
	// stored tree; a new policy changes this number, never the author source.
	// 2: the spoiler, callout and chart nodes and the "++" underline (IMPL-078).
	ContentPolicy = 2
)

// Limits of one parsed content tree (09 §13, MF0). They bound the tree, not
// the source length, which [ValidateText] and the agent result limit check.
const (
	MaxContentSourceBytes = 256 << 10
	MaxContentNodes       = 4000
	MaxContentDepth       = 24
	MaxTableColumns       = 32
	MaxTableCells         = 2000
	MaxCodeLanguageLen    = 32
	MaxURLLen             = 2048
	// MaxCalloutTitleRunes bounds the title of a callout.
	MaxCalloutTitleRunes = 200
)

// Bounds of the charts of one message (09 §3.3 and §6, D-183 item 6). They mirror chartLimits of
// frontend/shared/src/lib/charts/chartSpec.ts; the shared corpus test keeps the two equal.
const (
	// MaxChartsPerMessage is how many chart blocks one message may hold; a fifth stays a code block.
	MaxChartsPerMessage = 4
	// MaxChartBytes is the size of the JSON of one chart in UTF-8 bytes.
	MaxChartBytes = 8 << 10
	// MaxChartPoints is how many rows of data one chart may hold.
	MaxChartPoints = 500
	// MaxChartSeries is how many series (or slices of a ring) one chart may hold.
	MaxChartSeries = 8
)

// Content warnings shown to the author in the preview.
const (
	// WarningUnclosedFence: the rest of the document after an unclosed
	// ``` is code, not lost text.
	WarningUnclosedFence = "unclosed_fence"
	// WarningChartRefused: a chart block failed the check of the subset and stays a code block; richtext.Check names why.
	WarningChartRefused = "chart_refused"
)

// Content rejection reasons; [ContentError] carries one of them.
const (
	RejectUnsafeHTML  = "unsafe_html"
	RejectUnsafeURL   = "unsafe_url"
	RejectTooComplex  = "too_complex"
	RejectTooLong     = "too_long"
	RejectInvalidUTF8 = "invalid_utf8"
)

// ContentError rejects a formatted source before it is stored: the author
// keeps the draft and the preview names the reason (09 §12–§13).
type ContentError struct {
	// Reason is one of the Reject* codes.
	Reason string
	// Detail is a short diagnostic (a tag or attribute name), never the source.
	Detail string
}

// Error describes the rejection without the source.
func (e *ContentError) Error() string {
	if e.Detail == "" {
		return "invalid argument: content rejected: " + e.Reason
	}
	return "invalid argument: content rejected: " + e.Reason + " (" + e.Detail + ")"
}

// NodeKind is the kind of one node of the content tree. Only these kinds
// exist; a renderer shows nothing else.
type NodeKind string

// Block and inline node kinds.
const (
	NodeParagraph       NodeKind = "paragraph"
	NodeHeading         NodeKind = "heading"
	NodeQuote           NodeKind = "quote"
	NodeBulletList      NodeKind = "bullet_list"
	NodeOrderedList     NodeKind = "ordered_list"
	NodeListItem        NodeKind = "list_item"
	NodeCodeBlock       NodeKind = "code_block"
	NodeTable           NodeKind = "table"
	NodeTableRow        NodeKind = "table_row"
	NodeTableHeaderCell NodeKind = "table_header_cell"
	NodeTableCell       NodeKind = "table_cell"
	NodeRule            NodeKind = "rule"
	NodeText            NodeKind = "text"
	NodeStrong          NodeKind = "strong"
	NodeEmphasis        NodeKind = "emphasis"
	NodeUnderline       NodeKind = "underline"
	NodeStrike          NodeKind = "strike"
	NodeCode            NodeKind = "code"
	NodeLink            NodeKind = "link"
	NodeBreak           NodeKind = "line_break"
	// NodeSpoiler is an inline run hidden until the reader touches it (D-183 item 3); the notification and the plain
	// projection show it as [SpoilerMask].
	NodeSpoiler NodeKind = "spoiler"
	// NodeCallout is a block with a tone, an optional title and blocks inside; Language is its tone, Text its title and
	// Checked is true when it starts collapsed.
	NodeCallout NodeKind = "callout"
	// NodeChart is a leaf block whose Text is the JSON of a chart specification that the parser has already checked
	// (a closed subset of Vega-Lite, specification 09 §3.3); a source that fails the check stays a code block.
	NodeChart NodeKind = "chart"
)

// Callout tones of [NodeCallout] (09 §3.2).
const (
	ToneNote    = "note"
	ToneTip     = "tip"
	ToneWarning = "warning"
	ToneDanger  = "danger"
	ToneSuccess = "success"
)

// CalloutTone reports whether s is one of the five callout tones.
func CalloutTone(s string) bool {
	switch s {
	case ToneNote, ToneTip, ToneWarning, ToneDanger, ToneSuccess:
		return true
	}
	return false
}

// Table cell alignments.
const (
	AlignLeft   = "left"
	AlignCenter = "center"
	AlignRight  = "right"
)

// Node is one node of a parsed message. Text carries the literal text of a
// text, inline code or code block node; Href a checked link target; Language
// a normalized label of a code block (only a label, never a command);
// Level a heading level 1..6 or the start of an ordered list; Align a cell
// alignment; Checked a static task-list mark (never a command).
type Node struct {
	Kind     NodeKind `json:"k"`
	Text     string   `json:"t,omitempty"`
	Href     string   `json:"h,omitempty"`
	Language string   `json:"l,omitempty"`
	Level    int      `json:"n,omitempty"`
	Align    string   `json:"a,omitempty"`
	Checked  *bool    `json:"c,omitempty"`
	Children []Node   `json:"ch,omitempty"`
}

// Content is the checked tree of a formatted message: the dialect and
// policy that built it, its blocks and author warnings. The author source
// stays in the message body; this tree is its safe representation.
type Content struct {
	Format   Format   `json:"format"`
	Dialect  string   `json:"dialect"`
	Policy   int      `json:"policy"`
	Blocks   []Node   `json:"blocks"`
	Warnings []string `json:"warnings,omitempty"`
}

func blockKinds() map[NodeKind]bool {
	return map[NodeKind]bool{
		NodeParagraph: true, NodeHeading: true, NodeQuote: true, NodeBulletList: true, NodeOrderedList: true,
		NodeCodeBlock: true, NodeTable: true, NodeRule: true, NodeCallout: true, NodeChart: true,
	}
}

func inlineKinds() map[NodeKind]bool {
	return map[NodeKind]bool{
		NodeText: true, NodeStrong: true, NodeEmphasis: true, NodeUnderline: true, NodeStrike: true,
		NodeCode: true, NodeLink: true, NodeBreak: true, NodeSpoiler: true,
	}
}

// Validate checks the whole tree against the node grammar and limits: only
// known kinds in their places, checked links, normalized languages, bounded
// size, depth and tables. A parser bug therefore cannot store an unsafe
// tree; the renderer relies on the same grammar.
func (c Content) Validate() error {
	if !c.Format.Rich() {
		return Invalid("content needs a rich format")
	}
	if (c.Format == FormatMarkdown) != (c.Dialect == DialectMarkdown) || (c.Format == FormatHTML) != (c.Dialect == DialectHTML) {
		return Invalid("content dialect does not match its format")
	}
	count, charts, cells := 0, 0, 0
	g := grammar{block: blockKinds(), inline: inlineKinds(), item: map[NodeKind]bool{NodeListItem: true}, charts: &charts, cells: &cells}
	for i := range c.Blocks {
		if err := g.node(c.Blocks[i], g.block, 1, &count); err != nil {
			return err
		}
	}
	return nil
}

func tooComplex(detail string) error { return &ContentError{Reason: RejectTooComplex, Detail: detail} }

// grammar is the allowed children of each node kind; charts counts the chart blocks and cells the table cells of the whole tree.
type grammar struct {
	block, inline, item map[NodeKind]bool
	charts, cells       *int
}

func (g grammar) node(n Node, allowed map[NodeKind]bool, depth int, count *int) error {
	*count++
	if *count > MaxContentNodes {
		return tooComplex("nodes")
	}
	if depth > MaxContentDepth {
		return tooComplex("depth")
	}
	if !allowed[n.Kind] {
		return Invalid("content node " + string(n.Kind) + " is not allowed here")
	}
	if !utf8.ValidString(n.Text) {
		return &ContentError{Reason: RejectInvalidUTF8}
	}
	children := g.inline
	switch n.Kind {
	case NodeHeading:
		if n.Level < 1 || n.Level > 6 {
			return Invalid("heading level must be 1..6")
		}
	case NodeQuote, NodeListItem:
		children = g.block
	case NodeCallout:
		if !CalloutTone(n.Language) {
			return Invalid("callout tone is not allowed")
		}
		if utf8.RuneCountInString(n.Text) > MaxCalloutTitleRunes {
			return tooComplex("callout title")
		}
		children = g.block
	case NodeChart:
		if len(n.Children) > 0 || n.Language != "" || n.Text == "" {
			return Invalid("chart is a leaf with a source")
		}
		if len(n.Text) > MaxChartBytes {
			return tooComplex("chart size")
		}
		*g.charts++
		if *g.charts > MaxChartsPerMessage {
			return tooComplex("charts")
		}
	case NodeBulletList, NodeOrderedList:
		children = g.item
	case NodeTable:
		return g.table(n, depth, count)
	case NodeLink:
		if _, ok := SafeURL(n.Href); !ok {
			return &ContentError{Reason: RejectUnsafeURL}
		}
	case NodeCodeBlock, NodeCode, NodeText, NodeBreak, NodeRule:
		if len(n.Children) > 0 {
			return Invalid("content leaf has children")
		}
		if n.Language != NormalizeLanguage(n.Language) {
			return Invalid("code language is not normalized")
		}
	}
	for i := range n.Children {
		if err := g.node(n.Children[i], children, depth+1, count); err != nil {
			return err
		}
	}
	return nil
}

func (g grammar) table(n Node, depth int, count *int) error {
	for _, row := range n.Children {
		if row.Kind != NodeTableRow {
			return Invalid("table holds only rows")
		}
		if len(row.Children) > MaxTableColumns {
			return tooComplex("columns")
		}
		// The cells of all the tables of a message are counted together, as [Content.Usage] reports them (review IMPL-078 F07).
		*g.cells += len(row.Children)
		if *g.cells > MaxTableCells {
			return tooComplex("cells")
		}
		*count++
		for _, cell := range row.Children {
			if cell.Kind != NodeTableCell && cell.Kind != NodeTableHeaderCell {
				return Invalid("table row holds only cells")
			}
			if cell.Align != "" && cell.Align != AlignLeft && cell.Align != AlignCenter && cell.Align != AlignRight {
				return Invalid("cell alignment is not allowed")
			}
			*count++
			for i := range cell.Children {
				if err := g.node(cell.Children[i], g.inline, depth+3, count); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// SafeURL returns the link target a message may carry: an absolute http,
// https or mailto URL, or an internal path starting with one "/". Control
// characters, spaces and every other scheme (javascript:, data:, file:,
// provider or terminal URIs) are refused (09 §12). The input is already
// decoded once by the parser; it is not decoded again here.
func SafeURL(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > MaxURLLen {
		return "", false
	}
	for _, r := range raw {
		if r < 0x21 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == '\\' {
			return "", false
		}
	}
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		return raw, true
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		if u.Host == "" || u.User != nil {
			return "", false
		}
		return raw, true
	case "mailto":
		if u.Opaque == "" {
			return "", false
		}
		return raw, true
	}
	return "", false
}

// NormalizeLanguage turns a code fence info word into a label: lowercase,
// at most [MaxCodeLanguageLen] of a-z, 0-9 and "+#.-_"; anything else is
// no language (09 §12: a label, not a file name or a command).
func NormalizeLanguage(info string) string {
	word, _, _ := strings.Cut(strings.TrimSpace(info), " ")
	word = strings.ToLower(word)
	if word == "" || len(word) > MaxCodeLanguageLen {
		return ""
	}
	for _, r := range word {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && !strings.ContainsRune("+#.-_", r) {
			return ""
		}
	}
	return word
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// ContentDigest is the semantic digest of a body: the legacy body digest
// for plain text, otherwise sha256 over the format, its dialect and the
// source (09 §13), so equal text in another format is another body.
func ContentDigest(format Format, body string) []byte {
	if !format.Rich() {
		return BodyDigest(body)
	}
	dialect := DialectMarkdown
	if format == FormatHTML {
		dialect = DialectHTML
	}
	return lengthPrefixedDigest(string(format), dialect, body)
}

// FormattedPayloadDigest is [PayloadDigest] that also covers the format: a
// plain command keeps its old digest, so a retry from an old client still
// replays; the same client request id in another format is a conflict.
func FormattedPayloadDigest(format Format, text, replyToID string, attachmentIDs []string) []byte {
	base := PayloadDigest(text, replyToID, attachmentIDs)
	if !format.Rich() {
		return base
	}
	return lengthPrefixedDigest("format", string(format), string(base))
}

func lengthPrefixedDigest(parts ...string) []byte {
	h := sha256.New()
	for _, part := range parts {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(part)))
		_, _ = h.Write(n[:])
		_, _ = h.Write([]byte(part))
	}
	return h.Sum(nil)
}
