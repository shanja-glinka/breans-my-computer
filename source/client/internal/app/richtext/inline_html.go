package richtext

import (
	"slices"
	"strings"

	gast "github.com/yuin/goldmark/ast"
	"golang.org/x/net/html"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/conversation"
)

// Markdown messages also honour the allowed HTML tags, as a Telegram-style
// mix of Markdown and HTML (owner decision, 4 October 2026): the sender never
// picks a format. Inline tags nest through a stack within one paragraph;
// active, unknown, unmatched or unclosed tags stay literal text, never a
// refusal. Blocks of raw HTML go through the BreansHTML builder and stay
// literal when it refuses them.

// inlineHTMLKinds are the inline tags a Markdown paragraph interprets.
func inlineHTMLKinds() map[string]conversation.NodeKind {
	return map[string]conversation.NodeKind{
		"b": conversation.NodeStrong, "strong": conversation.NodeStrong, "i": conversation.NodeEmphasis, "em": conversation.NodeEmphasis,
		"u": conversation.NodeUnderline, "s": conversation.NodeStrike, "del": conversation.NodeStrike, "strike": conversation.NodeStrike,
		"code": conversation.NodeCode, "a": conversation.NodeLink,
	}
}

// inlineTag is one parsed raw inline HTML token.
type inlineTag struct {
	name        string
	closing     bool
	selfClosing bool
	attrs       []attribute
}

// parseInlineTag reads exactly one start, end or self-closing tag.
func parseInlineTag(raw string) (inlineTag, bool) {
	z := html.NewTokenizer(strings.NewReader(raw))
	tt := z.Next()
	if string(z.Raw()) != raw {
		return inlineTag{}, false
	}
	switch tt {
	case html.StartTagToken, html.SelfClosingTagToken:
		name, attrs := tagOf(z)
		return inlineTag{name: name, selfClosing: tt == html.SelfClosingTagToken, attrs: attrs}, true
	case html.EndTagToken:
		name, _ := z.TagName()
		return inlineTag{name: string(name), closing: true}, true
	default:
		return inlineTag{}, false
	}
}

// inlineFrame is one open allowed tag; transparent frames (a refused link
// target) keep their words without a wrapper.
type inlineFrame struct {
	tag         string
	raw         string
	node        conversation.Node
	transparent bool
	b           inlineBuilder
}

// maxInlineHTMLDepth caps the open inline tags of one paragraph. Half of
// the content depth leaves room for enclosing quotes and lists; a deeper tag
// stays literal text, so a pile of nested tags is never a refusal.
const maxInlineHTMLDepth = conversation.MaxContentDepth / 2

// sequence converts the inline children of parent, interpreting allowed
// raw HTML tags between them.
func (m mdConverter) sequence(parent gast.Node) []conversation.Node {
	root := &inlineBuilder{}
	var stack []*inlineFrame
	current := func() *inlineBuilder {
		if len(stack) == 0 {
			return root
		}
		return &stack[len(stack)-1].b
	}
	kinds := inlineHTMLKinds()
	for n := parent.FirstChild(); n != nil; n = n.NextSibling() {
		raw, ok := n.(*gast.RawHTML)
		if !ok {
			m.inline(current(), n)
			continue
		}
		text := m.rawHTML(raw)
		tag, parsed := parseInlineTag(text)
		if !parsed || unsafeInlineTag(tag) {
			current().text(text)
			continue
		}
		if tag.name == "br" && !tag.closing {
			current().lineBreak()
			continue
		}
		kind, allowed := kinds[tag.name]
		switch {
		case !allowed || tag.selfClosing:
			current().text(text)
		case !tag.closing && len(stack) >= maxInlineHTMLDepth:
			current().text(text)
		case !tag.closing && kind == conversation.NodeCode:
			if end, literal, found := m.codeSpan(raw, n); found {
				current().add(conversation.Node{Kind: conversation.NodeCode, Text: literal})
				n = end
			} else {
				current().text(text)
			}
		case !tag.closing:
			frame := &inlineFrame{tag: tag.name, raw: text, node: conversation.Node{Kind: kind}}
			if kind == conversation.NodeLink {
				href, safe := conversation.SafeURL(attributeValue(tag.attrs, "href"))
				frame.node.Href, frame.transparent = href, !safe
			}
			stack = append(stack, frame)
		default:
			at := -1
			for i, f := range slices.Backward(stack) {
				if f.tag == tag.name {
					at = i
					break
				}
			}
			if at < 0 {
				current().text(text)
				continue
			}
			for len(stack) > at+1 {
				stack = unwrapFrame(stack, root)
			}
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			closeFrame(top, current())
		}
	}
	for len(stack) > 0 {
		stack = unwrapFrame(stack, root)
	}
	return root.nodes
}

// rawHTML is the source text of one raw inline HTML node.
func (m mdConverter) rawHTML(raw *gast.RawHTML) string {
	var src strings.Builder
	for i := range raw.Segments.Len() {
		seg := raw.Segments.At(i)
		src.Write(seg.Value(m.src))
	}
	return src.String()
}

// codeSpan finds the </code> that closes the <code> node open, among its
// following siblings. Like Telegram, the span between them is literal: the
// source text as written, with no Markdown or HTML interpreted inside. found
// is false when no closing tag follows, and the open tag is then handled as
// an unclosed one that stays literal text.
func (m mdConverter) codeSpan(open *gast.RawHTML, from gast.Node) (end gast.Node, literal string, found bool) {
	for n := from.NextSibling(); n != nil; n = n.NextSibling() {
		raw, ok := n.(*gast.RawHTML)
		if !ok || raw.Segments.Len() == 0 {
			continue
		}
		if tag, parsed := parseInlineTag(m.rawHTML(raw)); parsed && tag.closing && tag.name == "code" {
			start := open.Segments.At(open.Segments.Len() - 1).Stop
			stop := raw.Segments.At(0).Start
			if start > stop {
				return nil, "", false
			}
			return n, string(m.src[start:stop]), true
		}
	}
	return nil, "", false
}

// unwrapFrame shows an unclosed tag as written and keeps its contents in
// the parent, which is the next frame below it or the root.
func unwrapFrame(stack []*inlineFrame, root *inlineBuilder) []*inlineFrame {
	top := stack[len(stack)-1]
	stack = stack[:len(stack)-1]
	target := root
	if len(stack) > 0 {
		target = &stack[len(stack)-1].b
	}
	target.text(top.raw)
	for _, n := range top.b.nodes {
		appendInline(target, n)
	}
	return stack
}

// closeFrame adds a matched tag's node to its parent.
func closeFrame(f *inlineFrame, target *inlineBuilder) {
	switch {
	case f.transparent:
		for _, n := range f.b.nodes {
			appendInline(target, n)
		}
	default:
		f.node.Children = f.b.nodes
		target.add(f.node)
	}
}

// appendInline keeps adjacent text merged through the builder.
func appendInline(b *inlineBuilder, n conversation.Node) {
	if n.Kind == conversation.NodeText {
		b.text(n.Text)
		return
	}
	b.add(n)
}

// unsafeInlineTag reports active elements and attributes, shown as text.
func unsafeInlineTag(t inlineTag) bool {
	if activeTag(t.name) {
		return true
	}
	for _, a := range t.attrs {
		if activeAttribute(a.key) {
			return true
		}
	}
	return false
}

func attributeValue(attrs []attribute, key string) string {
	for _, a := range attrs {
		if a.key == key {
			return a.value
		}
	}
	return ""
}

// htmlBlock interprets a block of raw HTML in a Markdown message; a refused
// block (active content) stays literal text.
func (m mdConverter) htmlBlock(v *gast.HTMLBlock) []conversation.Node {
	raw := m.lines(v)
	if v.HasClosure() {
		raw += string(v.ClosureLine.Value(m.src))
	}
	if c, err := parseHTML(raw); err == nil && len(c.Blocks) > 0 {
		return c.Blocks
	}
	var b inlineBuilder
	for i, line := range strings.Split(strings.TrimRight(raw, "\n"), "\n") {
		if i > 0 {
			b.lineBreak()
		}
		b.text(line)
	}
	return []conversation.Node{{Kind: conversation.NodeParagraph, Children: trimBreaks(b.nodes)}}
}
