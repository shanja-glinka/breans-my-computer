package richtext

import (
	"strings"

	gast "github.com/yuin/goldmark/ast"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/conversation"
)

// convState is what one conversion of a message shares between its blocks: the chart fences met, the charts accepted so
// far (a message holds at most [conversation.MaxChartsPerMessage]) and the reasons the refused ones were refused for.
type convState struct {
	fences, charts int
	issues         []Issue
}

// chartBlock turns a fenced block of language chart into a chart node when its source passes the check of the subset and
// the message has room for one more; every other chart fence stays a code block, with the reason kept for [Check].
func (m mdConverter) chartBlock(v *gast.FencedCodeBlock) conversation.Node {
	source := strings.TrimSuffix(m.lines(v), "\n")
	code := conversation.Node{Kind: conversation.NodeCodeBlock, Language: "chart", Text: source}
	m.state.fences++
	issues := CheckChartSource(source)
	if len(issues) == 0 && m.state.charts >= conversation.MaxChartsPerMessage {
		issues = []ChartIssue{{Code: issueTooManyCharts}}
	}
	if len(issues) > 0 {
		line := m.line(v)
		for _, issue := range issues {
			m.state.issues = append(m.state.issues, Issue{Code: issue.Code, Path: issue.Path, Line: line, Chart: m.state.fences})
		}
		return code
	}
	m.state.charts++
	return conversation.Node{Kind: conversation.NodeChart, Text: source}
}

// line is the 1-based line of the source where a block starts.
func (m mdConverter) line(n gast.Node) int {
	start := 0
	if f, ok := n.(*gast.FencedCodeBlock); ok && f.Info != nil {
		start = f.Info.Segment.Start
	} else if lines := n.Lines(); lines != nil && lines.Len() > 0 {
		start = lines.At(0).Start
	}
	return 1 + strings.Count(string(m.src[:min(start, len(m.src))]), "\n")
}

// calloutMarker reads the first line of a quote as GitHub and Obsidian write a callout: "[!tone]" with an optional "+" or "-"
// (collapsed) and the title after it. ok is false for a quote that is not one (an unknown tone, an escaped bracket).
func calloutMarker(line string) (tone string, collapsed bool, rest string, ok bool) {
	if !strings.HasPrefix(line, "[!") {
		return "", false, "", false
	}
	end := strings.IndexByte(line, ']')
	if end < 0 {
		return "", false, "", false
	}
	tone = strings.ToLower(line[2:end])
	if !conversation.CalloutTone(tone) {
		return "", false, "", false
	}
	rest = line[end+1:]
	if strings.HasPrefix(rest, "-") || strings.HasPrefix(rest, "+") {
		collapsed = rest[0] == '-'
		rest = rest[1:]
	}
	if rest != "" && rest[0] != ' ' && rest[0] != '\t' {
		return "", false, "", false
	}
	return tone, collapsed, rest, true
}

// callout converts a block quote that opens with a callout marker into a callout node, or returns false for an ordinary
// quote. The first line after the marker is the title; the rest of that paragraph and the blocks after it are the body.
func (m mdConverter) callout(q *gast.Blockquote) (conversation.Node, bool) {
	first, ok := q.FirstChild().(*gast.Paragraph)
	if !ok || first.Lines().Len() == 0 {
		return conversation.Node{}, false
	}
	seg := first.Lines().At(0)
	tone, collapsed, _, ok := calloutMarker(strings.TrimRight(string(seg.Value(m.src)), "\r\n"))
	if !ok {
		return conversation.Node{}, false
	}
	inlines := m.sequence(first)
	// The marker is the start of the first text; what follows it on the line is the title.
	if len(inlines) == 0 || inlines[0].Kind != conversation.NodeText {
		return conversation.Node{}, false
	}
	_, _, rest, ok := calloutMarker(inlines[0].Text)
	if !ok {
		return conversation.Node{}, false
	}
	inlines[0].Text = strings.TrimLeft(rest, " \t")
	if inlines[0].Text == "" {
		inlines = inlines[1:]
	}
	title, body := splitTitle(inlines)
	node := conversation.Node{Kind: conversation.NodeCallout, Language: tone, Text: plainInline(title)}
	if collapsed {
		yes := true
		node.Checked = &yes
	}
	if body = trimBreaks(body); len(body) > 0 {
		node.Children = append(node.Children, conversation.Node{Kind: conversation.NodeParagraph, Children: body})
	}
	node.Children = append(node.Children, m.blocksAfter(first)...)
	return node, true
}

// blocksAfter converts the siblings that follow a block.
func (m mdConverter) blocksAfter(first gast.Node) []conversation.Node {
	var out []conversation.Node
	for n := first.NextSibling(); n != nil; n = n.NextSibling() {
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

// splitTitle cuts inline nodes at the first line break: the nodes before it, and the nodes after it.
func splitTitle(nodes []conversation.Node) (title, body []conversation.Node) {
	for i, n := range nodes {
		if n.Kind == conversation.NodeBreak {
			return nodes[:i], nodes[i+1:]
		}
	}
	return nodes, nil
}

// plainInline is the words of inline nodes on one line; a spoiler is the mask, so a title never shows what is hidden.
func plainInline(nodes []conversation.Node) string {
	c := conversation.Content{Blocks: []conversation.Node{{Kind: conversation.NodeParagraph, Children: nodes}}}
	return strings.TrimSpace(strings.Join(strings.Fields(c.PlainText()), " "))
}
