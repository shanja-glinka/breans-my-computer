package richtext

import (
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/html"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/conversation"
)

// htmlTags maps the BreansHTML v1 allowlist (09 §12) to node kinds; ""
// marks tags without a node of their own.
func htmlTags() map[string]conversation.NodeKind {
	return map[string]conversation.NodeKind{
		"p": conversation.NodeParagraph, "br": conversation.NodeBreak, "hr": conversation.NodeRule,
		"h1": conversation.NodeHeading, "h2": conversation.NodeHeading, "h3": conversation.NodeHeading,
		"h4": conversation.NodeHeading, "h5": conversation.NodeHeading, "h6": conversation.NodeHeading,
		"b": conversation.NodeStrong, "strong": conversation.NodeStrong, "i": conversation.NodeEmphasis, "em": conversation.NodeEmphasis,
		"u": conversation.NodeUnderline, "s": conversation.NodeStrike, "del": conversation.NodeStrike,
		"a": conversation.NodeLink, "blockquote": conversation.NodeQuote, "code": conversation.NodeCode, "pre": conversation.NodeCodeBlock,
		"ul": conversation.NodeBulletList, "ol": conversation.NodeOrderedList, "li": conversation.NodeListItem,
		"table": conversation.NodeTable, "thead": "", "tbody": "", "tfoot": "", "tr": conversation.NodeTableRow,
		"th": conversation.NodeTableHeaderCell, "td": conversation.NodeTableCell, "html": "", "body": "",
	}
}

// activeTag reports elements that execute, load, submit or swallow text:
// they are refused before anything is stored, not shown as text (09 §12).
func activeTag(name string) bool {
	switch name {
	case "script", "style", "iframe", "frame", "frameset", "object", "embed", "applet", "form", "input", "button",
		"textarea", "select", "option", "svg", "math", "link", "meta", "base", "template", "noscript", "noembed",
		"noframes", "xmp", "plaintext", "title", "portal", "dialog", "video", "audio", "source", "track", "canvas",
		"img", "picture", "image", "param", "fencedframe", "slot", "head":
		return true
	}
	return false
}

// activeAttribute reports attributes refused on any tag: event handlers,
// inline styles and alternative document or action sources.
func activeAttribute(name string) bool {
	return strings.HasPrefix(name, "on") || name == "style" || name == "srcdoc" || name == "formaction" ||
		name == "action" || name == "xlink:href" || name == "src" || name == "srcset" || name == "background" || name == "ping"
}

func unsafeHTML(detail string) error {
	return &conversation.ContentError{Reason: conversation.RejectUnsafeHTML, Detail: detail}
}

// frame is one open element of the HTML builder. node is nil for a
// transparent element (thead, tbody, a without href); collect marks pre and
// code, whose descendants are text only.
type frame struct {
	tag      string
	node     *conversation.Node
	implicit bool
	collect  bool
}

type htmlBuilder struct {
	root     conversation.Node
	stack    []frame
	warnings []string
}

// parseHTML is BreansHTML v1 with the Breans fence extension (09 §12): a
// structural tokenizer walks the source; a line of ``` in a text position
// outside pre/code opens a fenced block whose body is taken literally from
// the source before any HTML interpretation; unknown safe tags are shown as
// written; active elements, handlers and refused URLs reject the message.
// Text is decoded once by the tokenizer and never re-parsed.
func parseHTML(source string) (conversation.Content, error) {
	b := &htmlBuilder{root: conversation.Node{Kind: conversation.NodeQuote}}
	b.stack = []frame{{tag: "#root", node: &b.root}}
	tags := htmlTags()
	offset := 0
	for offset < len(source) {
		next, err := b.tokenize(source, offset, tags)
		if err != nil {
			return conversation.Content{}, err
		}
		offset = next
	}
	b.closeTo(0)
	return conversation.Content{Dialect: conversation.DialectHTML, Blocks: b.root.Children, Warnings: b.warnings}, nil
}

// tokenize reads tokens from offset until the source ends or a fence opens;
// it returns where to continue.
func (b *htmlBuilder) tokenize(source string, offset int, tags map[string]conversation.NodeKind) (int, error) {
	z := html.NewTokenizer(strings.NewReader(source[offset:]))
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			if errors.Is(z.Err(), io.EOF) {
				return len(source), nil
			}
			return 0, z.Err()
		}
		raw := string(z.Raw())
		start := offset
		offset += len(raw)
		switch tt {
		case html.TextToken:
			if fence, ok := b.findFence(source, start, raw); ok {
				b.text(html.UnescapeString(raw[:fence-start]))
				return b.fence(source, fence), nil
			}
			b.text(string(z.Text()))
		case html.StartTagToken, html.SelfClosingTagToken:
			name, attrs := tagOf(z)
			if err := b.start(name, attrs, raw, tt == html.SelfClosingTagToken, tags); err != nil {
				return 0, err
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			b.end(string(name), raw, tags)
		case html.CommentToken, html.DoctypeToken, html.ErrorToken:
			// Comments and doctypes carry nothing to show.
		}
	}
}

type attribute struct{ key, value string }

func tagOf(z *html.Tokenizer) (string, []attribute) {
	name, more := z.TagName()
	var attrs []attribute
	for more {
		var k, v []byte
		k, v, more = z.TagAttr()
		attrs = append(attrs, attribute{key: strings.ToLower(string(k)), value: string(v)})
	}
	return strings.ToLower(string(name)), attrs
}

// findFence finds the start of a fence-opening line inside a text token:
// the line starts at the token start after a newline (or the document
// start) or after a newline inside the token, has at most three spaces,
// three or more backticks and an info string without backticks. Text
// inside pre/code is never a fence (step 3).
func (b *htmlBuilder) findFence(source string, start int, raw string) (int, bool) {
	if b.collecting() {
		return 0, false
	}
	for i := 0; i < len(raw); {
		pos := start + i
		if pos == 0 || source[pos-1] == '\n' {
			if _, _, ok := fenceOpen(source[pos:]); ok {
				return pos, true
			}
		}
		next := strings.IndexByte(raw[i:], '\n')
		if next < 0 {
			break
		}
		i += next + 1
	}
	return 0, false
}

// fenceOpen reads an opening fence line: indent (≤3 spaces), the backtick
// count and the info string.
func fenceOpen(s string) (indent, ticks int, ok bool) {
	line, _, _ := strings.Cut(s, "\n")
	for indent < len(line) && indent < 4 && line[indent] == ' ' {
		indent++
	}
	if indent > 3 {
		return 0, 0, false
	}
	for indent+ticks < len(line) && line[indent+ticks] == '`' {
		ticks++
	}
	if ticks < 3 || strings.ContainsRune(line[indent+ticks:], '`') {
		return 0, 0, false
	}
	return indent, ticks, true
}

// fence adds the fenced block starting at pos and returns the offset after
// its closing line. The body is the literal source (step 4–5): no entity
// decoding, no tags; only the fence's own indentation is removed. Without a
// closing line the rest of the document is code and the author is warned
// (step 6).
func (b *htmlBuilder) fence(source string, pos int) int {
	indent, ticks, _ := fenceOpen(source[pos:])
	firstLine, _, _ := strings.Cut(source[pos:], "\n")
	info := strings.TrimSpace(firstLine[indent+ticks:])
	bodyStart := pos + len(firstLine) + 1
	var body strings.Builder
	end := len(source)
	closed := false
	for i := bodyStart; i < len(source); {
		line, _, found := strings.Cut(source[i:], "\n")
		next := i + len(line) + 1
		if !found {
			next = len(source)
		}
		if fenceClose(line, ticks) {
			end, closed = next, true
			break
		}
		body.WriteString(stripIndent(line, indent))
		if found {
			body.WriteByte('\n')
		}
		i = next
	}
	if bodyStart > len(source) {
		end = len(source)
	}
	if !closed {
		b.warnings = append(b.warnings, conversation.WarningUnclosedFence)
	}
	b.closeToBlockContainer()
	b.appendBlock(conversation.Node{Kind: conversation.NodeCodeBlock, Language: conversation.NormalizeLanguage(info), Text: strings.TrimSuffix(body.String(), "\n")})
	return end
}

func fenceClose(line string, ticks int) bool {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 {
		return false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == '`' {
		n++
	}
	return n >= ticks && strings.TrimRight(trimmed[n:], " \t") == ""
}

func stripIndent(line string, indent int) string {
	for i := 0; i < indent && strings.HasPrefix(line, " "); i++ {
		line = line[1:]
	}
	return line
}

func (b *htmlBuilder) top() *frame { return &b.stack[len(b.stack)-1] }

func (b *htmlBuilder) collecting() bool {
	for i := range b.stack {
		if b.stack[i].collect {
			return true
		}
	}
	return false
}

// blockContainer reports frames whose children are blocks.
func blockContainer(f frame) bool {
	if f.node == nil {
		return false
	}
	switch f.node.Kind {
	case conversation.NodeQuote, conversation.NodeListItem:
		return true
	}
	return false
}

// container is the nearest frame with a node.
func (b *htmlBuilder) container() *frame {
	for i := len(b.stack) - 1; i >= 0; i-- {
		if b.stack[i].node != nil {
			return &b.stack[i]
		}
	}
	return &b.stack[0]
}

// pop closes the top frame and attaches its node to the parent node.
func (b *htmlBuilder) pop() {
	f := b.stack[len(b.stack)-1]
	b.stack = b.stack[:len(b.stack)-1]
	if f.node == nil || len(b.stack) == 0 {
		return
	}
	n := *f.node
	switch n.Kind {
	case conversation.NodeParagraph, conversation.NodeHeading, conversation.NodeTableCell, conversation.NodeTableHeaderCell:
		n.Children = trimBreaks(n.Children)
		if n.Kind == conversation.NodeParagraph && len(n.Children) == 0 {
			return
		}
	case conversation.NodeCodeBlock:
		n.Text = strings.TrimPrefix(n.Text, "\n")
	}
	parent := b.container()
	parent.node.Children = append(parent.node.Children, n)
}

func (b *htmlBuilder) closeTo(depth int) {
	for len(b.stack) > depth+1 {
		b.pop()
	}
}

// closeToBlockContainer closes implicit paragraphs and open inline or
// leaf-block elements so a fenced block can start; it stops at a list or
// table, where [htmlBuilder.appendBlock] decides the place.
func (b *htmlBuilder) closeToBlockContainer() {
	for len(b.stack) > 1 && !blockContainer(*b.top()) {
		if f := b.top(); f.node != nil {
			switch f.node.Kind {
			case conversation.NodeBulletList, conversation.NodeOrderedList, conversation.NodeTable,
				conversation.NodeTableRow, conversation.NodeTableCell, conversation.NodeTableHeaderCell:
				return
			}
		}
		b.pop()
	}
}

func (b *htmlBuilder) appendBlock(n conversation.Node) {
	parent := b.container()
	switch parent.node.Kind {
	case conversation.NodeQuote, conversation.NodeListItem:
		parent.node.Children = append(parent.node.Children, n)
	case conversation.NodeTableCell, conversation.NodeTableHeaderCell:
		// A code block or rule inside a cell becomes inline content.
		if n.Kind == conversation.NodeCodeBlock {
			parent.node.Children = append(parent.node.Children, conversation.Node{Kind: conversation.NodeCode, Text: n.Text})
		}
	default:
		b.closeTo(0)
		b.root.Children = append(b.root.Children, n)
	}
}

// inlineTarget returns the node receiving inline content, opening an
// implicit paragraph inside a block container; nil drops the content
// (formatting whitespace between rows or items).
func (b *htmlBuilder) inlineTarget(blank bool) *conversation.Node {
	f := b.container()
	switch f.node.Kind {
	case conversation.NodeQuote, conversation.NodeListItem:
		if blank {
			return nil
		}
		b.stack = append(b.stack, frame{tag: "#p", node: &conversation.Node{Kind: conversation.NodeParagraph}, implicit: true})
		return b.top().node
	case conversation.NodeBulletList, conversation.NodeOrderedList:
		if blank {
			return nil
		}
		b.stack = append(b.stack, frame{tag: "li", node: &conversation.Node{Kind: conversation.NodeListItem}, implicit: true})
		return b.inlineTarget(false)
	case conversation.NodeTable:
		if blank {
			return nil
		}
		b.stack = append(b.stack, frame{tag: "tr", node: &conversation.Node{Kind: conversation.NodeTableRow}, implicit: true})
		return b.inlineTarget(false)
	case conversation.NodeTableRow:
		if blank {
			return nil
		}
		b.stack = append(b.stack, frame{tag: "td", node: &conversation.Node{Kind: conversation.NodeTableCell}, implicit: true})
		return b.top().node
	}
	return f.node
}

// text adds decoded text: inside pre/code it is code text; elsewhere each
// newline is a line break (09 §12: lines and blank lines are kept).
func (b *htmlBuilder) text(s string) {
	if s == "" {
		return
	}
	if b.collecting() {
		b.container().node.Text += s
		return
	}
	target := b.inlineTarget(strings.TrimSpace(s) == "")
	if target == nil {
		return
	}
	ib := inlineBuilder{nodes: target.Children}
	for i, line := range strings.Split(s, "\n") {
		if i > 0 {
			ib.lineBreak()
		}
		ib.text(line)
	}
	target.Children = ib.nodes
}

func (b *htmlBuilder) start(name string, attrs []attribute, raw string, selfClosing bool, tags map[string]conversation.NodeKind) error {
	for _, a := range attrs {
		if activeAttribute(a.key) {
			return unsafeHTML(a.key)
		}
	}
	if activeTag(name) {
		return unsafeHTML(name)
	}
	kind, known := tags[name]
	if !known {
		// An unknown safe tag is shown as written.
		b.text(raw)
		return nil
	}
	if b.collecting() {
		if name == "br" {
			b.container().node.Text += "\n"
		}
		return nil
	}
	switch kind {
	case conversation.NodeBreak:
		if t := b.inlineTarget(false); t != nil {
			t.Children = append(t.Children, conversation.Node{Kind: conversation.NodeBreak})
		}
		return nil
	case conversation.NodeRule:
		b.closeToBlockContainer()
		b.appendBlock(conversation.Node{Kind: conversation.NodeRule})
		return nil
	case "":
		return nil // thead/tbody/tfoot are transparent
	}
	node := &conversation.Node{Kind: kind}
	f := frame{tag: name, node: node}
	switch kind {
	case conversation.NodeHeading:
		node.Level = int(name[1] - '0')
		b.openBlock()
	case conversation.NodeParagraph, conversation.NodeQuote, conversation.NodeBulletList, conversation.NodeOrderedList, conversation.NodeTable:
		b.openBlock()
		if kind == conversation.NodeOrderedList {
			node.Level = 1
			for _, a := range attrs {
				if a.key == "start" {
					if v, err := strconv.Atoi(strings.TrimSpace(a.value)); err == nil && v >= 0 && v < 1<<30 {
						node.Level = v
					}
				}
			}
		}
	case conversation.NodeCodeBlock:
		b.openBlock()
		f.collect = true
	case conversation.NodeListItem:
		b.closeUntil(conversation.NodeBulletList, conversation.NodeOrderedList)
		if k := b.container().node.Kind; k != conversation.NodeBulletList && k != conversation.NodeOrderedList {
			b.openBlock()
			b.stack = append(b.stack, frame{tag: "ul", node: &conversation.Node{Kind: conversation.NodeBulletList}, implicit: true})
		}
	case conversation.NodeTableRow:
		b.closeUntil(conversation.NodeTable)
		if b.container().node.Kind != conversation.NodeTable {
			b.openBlock()
			b.stack = append(b.stack, frame{tag: "table", node: &conversation.Node{Kind: conversation.NodeTable}, implicit: true})
		}
	case conversation.NodeTableCell, conversation.NodeTableHeaderCell:
		b.closeUntil(conversation.NodeTableRow)
		if b.container().node.Kind != conversation.NodeTableRow {
			b.closeUntil(conversation.NodeTable)
			if b.container().node.Kind != conversation.NodeTable {
				b.openBlock()
				b.stack = append(b.stack, frame{tag: "table", node: &conversation.Node{Kind: conversation.NodeTable}, implicit: true})
			}
			b.stack = append(b.stack, frame{tag: "tr", node: &conversation.Node{Kind: conversation.NodeTableRow}, implicit: true})
		}
		for _, a := range attrs {
			if a.key == "align" {
				switch v := strings.ToLower(strings.TrimSpace(a.value)); v {
				case conversation.AlignLeft, conversation.AlignCenter, conversation.AlignRight:
					node.Align = v
				}
			}
		}
	case conversation.NodeLink:
		href := ""
		for _, a := range attrs {
			if a.key == "href" {
				href = a.value
			}
		}
		if href == "" {
			f.node = nil // an anchor without a target is plain text
		} else if node.Href, known = conversation.SafeURL(href); !known {
			return &conversation.ContentError{Reason: conversation.RejectUnsafeURL, Detail: "a"}
		}
		if t := b.inlineTarget(false); t == nil {
			return nil
		}
	case conversation.NodeCode:
		if b.inlineTarget(false) == nil {
			return nil
		}
		f.collect = true
	default: // inline formatting
		if b.inlineTarget(false) == nil {
			return nil
		}
	}
	if selfClosing {
		return nil
	}
	b.stack = append(b.stack, f)
	if kind == conversation.NodeCodeBlock {
		b.preLanguage(attrs)
	}
	return nil
}

// preLanguage reads a language label from class="language-x" of pre.
func (b *htmlBuilder) preLanguage(attrs []attribute) {
	for _, a := range attrs {
		if a.key == "class" {
			for word := range strings.FieldsSeq(a.value) {
				if lang, ok := strings.CutPrefix(word, "language-"); ok {
					b.top().node.Language = conversation.NormalizeLanguage(lang)
				}
			}
		}
	}
}

// openBlock closes everything up to the nearest block container (or the
// root) before a block element.
func (b *htmlBuilder) openBlock() {
	for len(b.stack) > 1 && !blockContainer(*b.top()) {
		b.pop()
	}
}

// closeUntil pops frames until the container has one of kinds, stopping at
// a block container.
func (b *htmlBuilder) closeUntil(kinds ...conversation.NodeKind) {
	for len(b.stack) > 1 {
		f := b.top()
		if f.node != nil {
			if slices.Contains(kinds, f.node.Kind) {
				return
			}
			if blockContainer(*f) && f.node.Kind != conversation.NodeListItem {
				return
			}
		}
		b.pop()
	}
}

func (b *htmlBuilder) end(name, raw string, tags map[string]conversation.NodeKind) {
	if _, known := tags[name]; !known {
		b.text(raw)
		return
	}
	if name == "br" || name == "hr" || name == "thead" || name == "tbody" || name == "tfoot" {
		return
	}
	for i := len(b.stack) - 1; i > 0; i-- {
		if b.stack[i].tag == name && !b.stack[i].implicit {
			// pre/code only end at their own closing tag.
			for j := len(b.stack) - 1; j > i; j-- {
				if b.stack[j].collect {
					return
				}
			}
			b.closeTo(i - 1)
			return
		}
	}
	// A stray closing tag closes nothing.
}
