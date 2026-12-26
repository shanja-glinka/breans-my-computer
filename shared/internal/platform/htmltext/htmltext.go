// Package htmltext reads HTML of strangers, a letter or a public page, as the plain text a person would see.
package htmltext

import (
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// maxLink is the longest address of a link the text keeps, in bytes.
const maxLink = 300

// Plain turns HTML into the text a reader sees: no scripts, no styles and nothing the document hides from the eye. Links keep their address.
func Plain(source string) string {
	root, err := html.Parse(strings.NewReader(source))
	if err != nil {
		return ""
	}
	var out strings.Builder
	write(&out, root)
	var lines []string
	for line := range strings.SplitSeq(out.String(), "\n") {
		line = strings.Join(strings.Fields(line), " ")
		if line != "" || len(lines) > 0 && lines[len(lines)-1] != "" {
			lines = append(lines, line)
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// write adds the text of a node; the parser keeps the tree shallow enough to walk.
func write(out *strings.Builder, n *html.Node) {
	if n.Type == html.TextNode {
		out.WriteString(strings.NewReplacer("\n", " ", "\r", " ").Replace(n.Data))
		return
	}
	if n.Type == html.ElementNode && unseen(n) {
		return
	}
	switch {
	case n.DataAtom == atom.Li:
		out.WriteString("\n- ")
	case n.DataAtom == atom.Td || n.DataAtom == atom.Th:
		out.WriteString(" ")
	case block(n.DataAtom):
		out.WriteString("\n")
	}
	from := out.Len()
	for child := range n.ChildNodes() {
		write(out, child)
	}
	if n.DataAtom == atom.A {
		link, shown := attribute(n, "href"), out.String()[from:]
		if strings.HasPrefix(link, "http") && len(link) <= maxLink && strings.TrimSpace(shown) != "" && !strings.Contains(shown, link) {
			out.WriteString(" (" + link + ")")
		}
	}
	if block(n.DataAtom) {
		out.WriteString("\n")
	}
}

func attribute(n *html.Node, name string) string {
	for _, a := range n.Attr {
		if a.Key == name {
			return strings.TrimSpace(a.Val)
		}
	}
	return ""
}

func unseen(n *html.Node) bool {
	switch n.DataAtom {
	case atom.Script, atom.Style, atom.Head, atom.Title, atom.Template, atom.Noscript, atom.Svg:
		return true
	}
	for _, a := range n.Attr {
		style := strings.ToLower(strings.Join(strings.Fields(a.Val), ""))
		if a.Key == "hidden" || a.Key == "style" && (strings.Contains(style, "display:none") || strings.Contains(style, "visibility:hidden")) {
			return true
		}
	}
	return false
}

func block(a atom.Atom) bool {
	switch a {
	case atom.P, atom.Div, atom.Br, atom.Tr, atom.Table, atom.Ul, atom.Ol, atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6, atom.Blockquote, atom.Hr, atom.Pre, atom.Section:
		return true
	}
	return false
}
