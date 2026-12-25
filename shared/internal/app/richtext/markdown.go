package richtext

import (
	"strings"

	"github.com/yuin/goldmark"
	gast "github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/conversation"
)

// markdownParser is BreansMarkdown v1: CommonMark with the GFM table,
// strikethrough and task-list extensions and the two Breans marks, ||spoiler|| and
// ++underline++ (extension.go); no footnotes, embeds or other
// plugins (09 §12). Callouts and charts are read from the blocks (callout.go). Raw HTML is interpreted only through the allowlist in
// content_inline_html.go. goldmark (MIT) only builds the AST here; its
// HTML renderer is never used.
func markdownParser() goldmark.Markdown {
	return goldmark.New(goldmark.WithExtensions(extension.Table, extension.Strikethrough, extension.TaskList, breansMarks{}))
}

// parseMarkdown converts the goldmark AST into the Breans tree. Allowed raw
// HTML becomes formatting and any other raw HTML literal text; a link with a refused target keeps its words and
// loses the target; an image is its alt text with a checked link (no
// fetch); a bare http or https address in a text is a link (autolink.go). Soft line breaks stay breaks, as a chat shows lines as typed.
func parseMarkdown(source string) (conversation.Content, []Issue) {
	src := []byte(source)
	doc := markdownParser().Parser().Parse(text.NewReader(src))
	m := mdConverter{src: src, state: &convState{}}
	return conversation.Content{Dialect: conversation.DialectMarkdown, Blocks: autolinkTree(m.blocks(doc))}, m.state.issues
}

type mdConverter struct {
	src   []byte
	state *convState
}

func (m mdConverter) blocks(parent gast.Node) []conversation.Node {
	var out []conversation.Node
	for n := parent.FirstChild(); n != nil; n = n.NextSibling() {
		if h, ok := n.(*gast.HTMLBlock); ok {
			out = append(out, m.htmlBlock(h)...)
			continue
		}
		if b, ok := m.block(n); ok {
			out = append(out, b)
		}
	}
	return out
}

func (m mdConverter) lines(n gast.Node) string {
	var b strings.Builder
	lines := n.Lines()
	for i := range lines.Len() {
		seg := lines.At(i)
		b.Write(seg.Value(m.src))
	}
	return b.String()
}

func (m mdConverter) block(n gast.Node) (conversation.Node, bool) {
	switch v := n.(type) {
	case *gast.Paragraph, *gast.TextBlock:
		return conversation.Node{Kind: conversation.NodeParagraph, Children: m.inlines(n)}, true
	case *gast.Heading:
		return conversation.Node{Kind: conversation.NodeHeading, Level: v.Level, Children: m.inlines(n)}, true
	case *gast.Blockquote:
		if callout, ok := m.callout(v); ok {
			return callout, true
		}
		return conversation.Node{Kind: conversation.NodeQuote, Children: m.blocks(n)}, true
	case *gast.List:
		list := conversation.Node{Kind: conversation.NodeBulletList}
		if v.IsOrdered() {
			list.Kind, list.Level = conversation.NodeOrderedList, max(v.Start, 0)
		}
		for item := v.FirstChild(); item != nil; item = item.NextSibling() {
			list.Children = append(list.Children, m.listItem(item))
		}
		return list, true
	case *gast.FencedCodeBlock:
		language := conversation.NormalizeLanguage(decodeOnce(string(v.Language(m.src))))
		if language == "chart" {
			return m.chartBlock(v), true
		}
		return conversation.Node{Kind: conversation.NodeCodeBlock, Language: language, Text: strings.TrimSuffix(m.lines(n), "\n")}, true
	case *gast.CodeBlock:
		return conversation.Node{Kind: conversation.NodeCodeBlock, Text: strings.TrimSuffix(m.lines(n), "\n")}, true
	case *gast.ThematicBreak:
		return conversation.Node{Kind: conversation.NodeRule}, true
	case *east.Table:
		return m.table(v), true
	}
	return conversation.Node{}, false
}

func (m mdConverter) listItem(item gast.Node) conversation.Node {
	out := conversation.Node{Kind: conversation.NodeListItem, Children: m.blocks(item)}
	// A task-list mark is the first inline of the first paragraph.
	if first := item.FirstChild(); first != nil {
		if box, ok := first.FirstChild().(*east.TaskCheckBox); ok {
			checked := box.IsChecked
			out.Checked = &checked
			if len(out.Children) > 0 && len(out.Children[0].Children) > 0 {
				rest := out.Children[0].Children
				if rest[0].Kind == conversation.NodeText {
					rest[0].Text = strings.TrimLeft(rest[0].Text, " ")
					if rest[0].Text == "" {
						rest = rest[1:]
					}
				}
				out.Children[0].Children = rest
			}
		}
	}
	return out
}

func (m mdConverter) table(t *east.Table) conversation.Node {
	out := conversation.Node{Kind: conversation.NodeTable}
	for row := t.FirstChild(); row != nil; row = row.NextSibling() {
		kind := conversation.NodeTableCell
		if _, header := row.(*east.TableHeader); header {
			kind = conversation.NodeTableHeaderCell
		}
		r := conversation.Node{Kind: conversation.NodeTableRow}
		for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
			c := conversation.Node{Kind: kind, Children: m.inlines(cell)}
			if tc, ok := cell.(*east.TableCell); ok {
				switch tc.Alignment {
				case east.AlignLeft:
					c.Align = conversation.AlignLeft
				case east.AlignCenter:
					c.Align = conversation.AlignCenter
				case east.AlignRight:
					c.Align = conversation.AlignRight
				case east.AlignNone:
				}
			}
			r.Children = append(r.Children, c)
		}
		out.Children = append(out.Children, r)
	}
	return out
}

func (m mdConverter) inlines(parent gast.Node) []conversation.Node {
	return trimBreaks(m.sequence(parent))
}

func (m mdConverter) children(n gast.Node) []conversation.Node {
	return m.sequence(n)
}

// rawText is the literal source text of an inline subtree.
func (m mdConverter) rawText(n gast.Node) string {
	var b strings.Builder
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch v := c.(type) {
		case *gast.Text:
			b.Write(v.Segment.Value(m.src))
			if v.SoftLineBreak() || v.HardLineBreak() {
				b.WriteByte(' ')
			}
		case *gast.String:
			b.Write(v.Value)
		default:
			b.WriteString(m.rawText(c))
		}
	}
	return b.String()
}

func (m mdConverter) inline(b *inlineBuilder, n gast.Node) {
	switch v := n.(type) {
	case *gast.Text:
		if v.IsRaw() {
			b.text(string(v.Segment.Value(m.src)))
		} else {
			b.text(decodeOnce(string(v.Segment.Value(m.src))))
		}
		if v.SoftLineBreak() || v.HardLineBreak() {
			b.lineBreak()
		}
	case *gast.String:
		if v.IsCode() || v.IsRaw() {
			b.text(string(v.Value))
		} else {
			b.text(decodeOnce(string(v.Value)))
		}
	case *gast.CodeSpan:
		code := m.rawText(v)
		b.add(conversation.Node{Kind: conversation.NodeCode, Text: code})
	case *gast.Emphasis:
		kind := conversation.NodeEmphasis
		if v.Level >= 2 {
			kind = conversation.NodeStrong
		}
		b.add(conversation.Node{Kind: kind, Children: m.children(v)})
	case *east.Strikethrough:
		b.add(conversation.Node{Kind: conversation.NodeStrike, Children: m.children(v)})
	case *markedSpan:
		kind := conversation.NodeUnderline
		if v.spoiler {
			kind = conversation.NodeSpoiler
		}
		if children := m.children(v); len(children) > 0 {
			b.add(conversation.Node{Kind: kind, Children: children})
		}
	case *gast.Link:
		m.link(b, string(v.Destination), m.children(v))
	case *gast.AutoLink:
		label := decodeOnce(string(v.Label(m.src)))
		m.link(b, string(v.URL(m.src)), []conversation.Node{{Kind: conversation.NodeText, Text: label}})
	case *gast.Image:
		// No hidden fetch: the alt text, linked when the target is allowed.
		alt := m.children(v)
		if len(alt) == 0 {
			alt = []conversation.Node{{Kind: conversation.NodeText, Text: decodeOnce(string(v.Destination))}}
		}
		m.link(b, string(v.Destination), alt)
	case *gast.RawHTML:
		for i := range v.Segments.Len() {
			seg := v.Segments.At(i)
			b.text(string(seg.Value(m.src)))
		}
	case *east.TaskCheckBox:
		// Read by listItem; a box elsewhere is not a command either.
	default:
		for c := n.FirstChild(); c != nil; c = c.NextSibling() {
			m.inline(b, c)
		}
	}
}

// link adds a link with a checked target, or only its words when the
// target is refused (09 §12: no javascript:, data:, file: or other schemes).
func (m mdConverter) link(b *inlineBuilder, destination string, children []conversation.Node) {
	href, ok := conversation.SafeURL(decodeOnce(destination))
	if !ok {
		for _, c := range children {
			if c.Kind == conversation.NodeText {
				b.text(c.Text)
			} else {
				b.add(c)
			}
		}
		return
	}
	b.add(conversation.Node{Kind: conversation.NodeLink, Href: href, Children: children})
}
