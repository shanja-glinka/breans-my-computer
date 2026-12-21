package conversation

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// SpoilerMask is what a place that cannot hide text shows for a spoiler (D-183 item 3): exactly six braille dots
// U+283F whatever the length of the hidden text, so the mask never tells how long the secret is.
const SpoilerMask = "\u283f\u283f\u283f\u283f\u283f\u283f"

// PreviewSegment is one run of a list preview: text, and whether the reader must see it hidden (a spoiler). A spoiler run
// never carries the hidden words: its text is always [SpoilerMask], so a client sizes the place it draws as particles by the
// mask and the length of a secret never leaves the server (D-183 item 3, review IMPL-078 F01).
type PreviewSegment struct {
	// Text is the run; for a spoiler run it is [SpoilerMask], whatever was hidden.
	Text string
	// Spoiler reports a run hidden until the reader touches it.
	Spoiler bool
}

// PreviewRunes is how many runes of a message the structured list preview carries; the preview of a list row shows a line
// or two, and the whole message is already in plainText.
const PreviewRunes = 300

// projection is a readable text built as runs, so one walk gives both the plain text (a spoiler as the mask) and the
// preview segments (a spoiler as a hidden run).
type projection struct{ segs []PreviewSegment }

// projectionMode selects the variant of the walk: address drops code, quotes and callouts (only @names of the visible
// text address an agent); preview words a table by its size, as a list row cannot show its cells.
type projectionMode struct{ address, preview bool }

func (p *projection) write(s string) {
	if s == "" {
		return
	}
	if n := len(p.segs); n > 0 && !p.segs[n-1].Spoiler {
		p.segs[n-1].Text += s
		return
	}
	p.segs = append(p.segs, PreviewSegment{Text: s})
}

// hidden adds a spoiler run. It takes no words: the run is the fixed mask, so no later step (a cut, a client) can read or
// measure what was hidden.
func (p *projection) hidden() {
	p.segs = append(p.segs, PreviewSegment{Text: SpoilerMask, Spoiler: true})
}

// flat is the text of the runs on one line (a spoiler run as its mask); only whether it is empty matters to the caller: the
// content of a spoiler that is nested in another run.
func (p *projection) flat() string {
	var b strings.Builder
	for _, seg := range p.segs {
		b.WriteString(seg.Text)
	}
	return strings.Join(strings.Fields(strings.ReplaceAll(b.String(), "\n", " ")), " ")
}

// trimRight drops the line breaks that end the text.
func (p *projection) trimRight() {
	for len(p.segs) > 0 {
		last := &p.segs[len(p.segs)-1]
		if last.Spoiler {
			return
		}
		last.Text = strings.TrimRight(last.Text, "\n")
		if last.Text != "" {
			return
		}
		p.segs = p.segs[:len(p.segs)-1]
	}
}

// indent puts prefix after every line break of the visible runs.
func (p *projection) indent(prefix string) {
	for i := range p.segs {
		if !p.segs[i].Spoiler {
			p.segs[i].Text = strings.ReplaceAll(p.segs[i].Text, "\n", "\n"+prefix)
		}
	}
}

func (p *projection) add(q *projection) {
	for _, seg := range q.segs {
		if seg.Spoiler {
			p.hidden()
		} else {
			p.write(seg.Text)
		}
	}
}

// plain is the runs as one text, every spoiler as [SpoilerMask].
func (p *projection) plain() string {
	var b strings.Builder
	for _, seg := range p.segs {
		if seg.Spoiler {
			b.WriteString(SpoilerMask)
		} else {
			b.WriteString(seg.Text)
		}
	}
	return b.String()
}

// PlainText is the readable projection of the tree for lists, search,
// notifications and «copy text» (09 §15): blocks on their own lines, list
// items with a mark, table cells separated by " | ", code verbatim, no tags
// and no link targets. A spoiler is [SpoilerMask] and a chart «График «title»»
// (D-183 item 3, 09 §3.6): this text never carries what a reader has not revealed.
func (c Content) PlainText() string {
	p := &projection{}
	writeBlocks(p, c.Blocks, "", projectionMode{})
	p.trimRight()
	return p.plain()
}

// PreviewSegments is the structured preview of a list row: the text of [Content.PlainText] as runs, a spoiler as a hidden
// run of [SpoilerMask] (never its words), a table as «Таблица N×M», a chart as «График «title»» and a callout as its words.
// Only the first maxRunes runes are kept (the whole text when maxRunes is not positive), ending in "…" when the rest is cut;
// a spoiler spends the fixed six runes of its mask and is never cut in part, so a cut cannot tell how long the hidden words were.
func (c Content) PreviewSegments(maxRunes int) []PreviewSegment {
	p := &projection{}
	writeBlocks(p, c.Blocks, "", projectionMode{preview: true})
	p.trimRight()
	segs := p.segs
	if maxRunes > 0 {
		segs = cutSegments(segs, maxRunes)
	}
	return segs
}

// PreviewPlainText is the words of [Content.PreviewSegments] without the runs: the projection a notification or a toast shows — a
// table as «Таблица N×M», a chart as «График «title»», a spoiler as [SpoilerMask] — so a place that cannot show runs reads what
// the row of a list reads (09 §3.6, review IMPL-078 F19).
func (c Content) PreviewPlainText() string {
	p := &projection{}
	writeBlocks(p, c.Blocks, "", projectionMode{preview: true})
	p.trimRight()
	return p.plain()
}

// cutSegments keeps the first maxRunes runes of the runs; a cut adds "…" to the last run. A spoiler run is the mask, six runes
// whatever it hides, and is kept whole or dropped whole.
func cutSegments(segs []PreviewSegment, maxRunes int) []PreviewSegment {
	out := make([]PreviewSegment, 0, len(segs))
	left := maxRunes
	for _, seg := range segs {
		n := utf8.RuneCountInString(seg.Text)
		if n <= left {
			out = append(out, seg)
			left -= n
			continue
		}
		if left > 0 && !seg.Spoiler {
			out = append(out, PreviewSegment{Text: string([]rune(seg.Text)[:left]), Spoiler: seg.Spoiler})
		}
		if len(out) > 0 && !out[len(out)-1].Spoiler {
			out[len(out)-1].Text += "…"
		} else {
			out = append(out, PreviewSegment{Text: "…"})
		}
		return out
	}
	return out
}

// AddressText is the plain projection without code, code blocks, quotes and callouts:
// the only text where an @name addresses an agent (09 §15, D-72). A quoted
// or code example never creates a hidden task. A spoiler hides its words only from the eye: they are
// the sender's own words and address like the words around them.
func (c Content) AddressText() string {
	p := &projection{}
	writeBlocks(p, c.Blocks, "", projectionMode{address: true})
	p.trimRight()
	return p.plain()
}

func writeBlocks(p *projection, blocks []Node, indent string, mode projectionMode) {
	for i, n := range blocks {
		if i > 0 && indent == "" && n.Kind != NodeRule {
			p.write("\n")
		}
		switch n.Kind {
		case NodeParagraph, NodeHeading:
			p.write(indent)
			writeInline(p, n.Children, mode)
			p.write("\n")
		case NodeQuote:
			if !mode.address {
				writeBlocks(p, n.Children, indent, mode)
			}
		case NodeCallout:
			if !mode.address {
				if n.Text != "" {
					p.write(indent + n.Text + "\n")
				}
				writeBlocks(p, n.Children, indent, mode)
			}
		case NodeChart:
			if !mode.address {
				p.write(indent + ChartLabel(n.Text) + "\n")
			}
		case NodeBulletList, NodeOrderedList:
			writeList(p, n, indent, mode)
		case NodeCodeBlock:
			if !mode.address {
				p.write(strings.TrimRight(n.Text, "\n"))
				p.write("\n")
			}
		case NodeTable:
			writeTable(p, n, indent, mode)
		case NodeRule:
			p.write("\n")
		}
	}
}

func writeList(p *projection, n Node, indent string, mode projectionMode) {
	for j, item := range n.Children {
		mark := "• "
		if n.Kind == NodeOrderedList {
			mark = itoa(max(n.Level, 1)+j) + ". "
		}
		if item.Checked != nil {
			mark = "[ ] "
			if *item.Checked {
				mark = "[x] "
			}
		}
		p.write(indent + mark)
		inner := &projection{}
		writeBlocks(inner, item.Children, "", mode)
		inner.trimRight()
		inner.indent(indent + "  ")
		p.add(inner)
		p.write("\n")
	}
}

func writeTable(p *projection, n Node, indent string, mode projectionMode) {
	if mode.preview {
		columns := 0
		for _, row := range n.Children {
			columns = max(columns, len(row.Children))
		}
		p.write(indent + "Таблица " + itoa(len(n.Children)) + "×" + itoa(columns) + "\n")
		return
	}
	for _, row := range n.Children {
		for k, cell := range row.Children {
			if k > 0 {
				p.write(" | ")
			}
			writeInline(p, cell.Children, mode)
		}
		p.write("\n")
	}
}

func writeInline(p *projection, nodes []Node, mode projectionMode) {
	for _, n := range nodes {
		switch n.Kind {
		case NodeText:
			p.write(n.Text)
		case NodeCode:
			if !mode.address {
				p.write(n.Text)
			}
		case NodeBreak:
			p.write("\n")
		case NodeSpoiler:
			if mode.address {
				writeInline(p, n.Children, mode)
				continue
			}
			inner := &projection{}
			writeInline(inner, n.Children, mode)
			if inner.flat() != "" {
				p.hidden()
			}
		default:
			writeInline(p, n.Children, mode)
		}
	}
}

// ChartLabel is the words that stand for a chart where it cannot be drawn: «График «title»», or «График» for a chart
// without a title. source is the JSON of the chart that the parser has checked.
func ChartLabel(source string) string {
	if title := ChartTitle(source); title != "" {
		return "График «" + title + "»"
	}
	return "График"
}

// ChartTitle reads the title of a chart specification as Vega-Lite writes it, a string or {"text": ...}; "" for none or
// for a source that is not JSON. It is the mirror of chartTitleOf of the shared client and reads a source exactly as the
// client does: a source over [MaxChartBytes] or with a lone surrogate escape is not read, a key is matched as written (not
// case-insensitively, as encoding/json would match a struct field), and the words are collapsed to one line of single
// spaces, trimmed.
func ChartTitle(source string) string {
	if len(source) > MaxChartBytes || HasLoneSurrogateEscape(source) {
		return ""
	}
	var spec map[string]json.RawMessage
	if json.Unmarshal([]byte(source), &spec) != nil {
		return ""
	}
	raw, ok := spec["title"]
	if !ok {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) != nil {
		var object map[string]json.RawMessage
		if json.Unmarshal(raw, &object) != nil || object == nil || json.Unmarshal(object["text"], &text) != nil {
			return ""
		}
	}
	// U+FEFF is an invisible mark that is cut out of the title, as the client does (textOf of chartSpec.ts): a title of nothing else is none.
	return strings.Join(strings.Fields(strings.ReplaceAll(text, "\uFEFF", "")), " ")
}

// HasLoneSurrogateEscape reports a JSON source that writes a lone UTF-16 surrogate as an escape ("\ud800" with no low surrogate
// after it, or a low one with no high before it). JavaScript keeps such a string as it is and Go's decoder turns it into U+FFFD,
// so two different names would become one: a source with one is not read by either side (the chart check says "json").
func HasLoneSurrogateEscape(source string) bool {
	hex4 := func(at int) (rune, bool) {
		if at+6 > len(source) || source[at] != '\\' || source[at+1] != 'u' {
			return 0, false
		}
		var v rune
		for _, c := range []byte(source[at+2 : at+6]) {
			switch {
			case c >= '0' && c <= '9':
				v = v<<4 | rune(c-'0')
			case c >= 'a' && c <= 'f':
				v = v<<4 | rune(c-'a'+10)
			case c >= 'A' && c <= 'F':
				v = v<<4 | rune(c-'A'+10)
			default:
				return 0, false
			}
		}
		return v, true
	}
	for i := 0; i < len(source); i++ {
		if source[i] != '\\' {
			continue
		}
		v, ok := hex4(i)
		switch {
		case !ok:
			i++ // an escaped character: the one after the backslash is not the start of another escape
		case v >= 0xDC00 && v <= 0xDFFF:
			return true
		case v >= 0xD800 && v <= 0xDBFF:
			low, paired := hex4(i + 6)
			if !paired || low < 0xDC00 || low > 0xDFFF {
				return true
			}
			i += 11
		default:
			i += 5
		}
	}
	return false
}
