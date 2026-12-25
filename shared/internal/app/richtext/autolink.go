package richtext

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/conversation"
)

// A bare address in a sentence is a link (IMPL-060: a thread message always showed one so; D-183): the tree the server stores
// holds it as a link node, so every client draws the same words. Only http and https, as the explicit links of the
// specification (09 §3, §12); "www." without a scheme, an e-mail address and every other scheme stay words, as they were.

// bareAddress finds the start of an address; its end is the next space, a bracket of markup or a quote of a phrase, and
// [trimAddress] then takes the punctuation of the sentence off the tail. A space is every one the client's "\s" reads as one (the vertical
// tab, a no-break space, the spaces of Unicode, the byte order mark and U+0085, the one control that [strings.TrimSpace] of SafeURL takes off, so
// the address has nothing left to trim and its words are its target), so the server and `textRuns` end an address at the same place; the
// rule is pinned by the corpus shared with the client (lib/links/linkCorpus.json).
var bareAddress = regexp.MustCompile(`(?i)https?://[^\s\x0b\x{85}\p{Z}\x{feff}<>"«»]+`)

// addressTail is the punctuation that ends a sentence after an address and is not part of it (a closing bracket only while
// the address has no opening one left unclosed).
const addressTail = ".,;:!?…'\"»)]"

// autolinkTree turns the bare addresses of the text nodes of a tree into links and returns the tree. It leaves alone a text
// inside a link, a code span and a code block (their words are not text nodes), and an address the link rule refuses
// ([conversation.SafeURL]). It never makes a tree the grammar would refuse: a link adds one node and one level, and when the
// node budget or the depth of the tree is spent the remaining addresses stay words.
func autolinkTree(blocks []conversation.Node) []conversation.Node {
	a := autolinker{budget: conversation.MaxContentNodes - countNodes(blocks)}
	return a.nodes(blocks, 1)
}

func countNodes(nodes []conversation.Node) int {
	total := 0
	for i := range nodes {
		total += 1 + countNodes(nodes[i].Children)
	}
	return total
}

// autolinker carries the nodes the tree may still grow by.
type autolinker struct{ budget int }

func (a *autolinker) nodes(list []conversation.Node, depth int) []conversation.Node {
	var out []conversation.Node
	changed := false
	for i := range list {
		n := list[i]
		switch n.Kind {
		case conversation.NodeLink:
			// A link holds no link.
		case conversation.NodeText:
			if pieces := a.split(n, depth); pieces != nil {
				if !changed {
					out, changed = append(make([]conversation.Node, 0, len(list)+len(pieces)), list[:i]...), true
				}
				out = append(out, pieces...)
				continue
			}
		default:
			if len(n.Children) > 0 {
				// The tree is the parser's own, built a moment ago: its children are changed in place.
				list[i].Children = a.nodes(n.Children, depth+1)
				n = list[i]
			}
		}
		if changed {
			out = append(out, n)
		}
	}
	if !changed {
		return list
	}
	return out
}

// split is the text node as words and links, or nil when it holds no address to link (or the tree may not grow by them).
func (a *autolinker) split(n conversation.Node, depth int) []conversation.Node {
	if depth >= conversation.MaxContentDepth || !strings.Contains(n.Text, "://") {
		return nil
	}
	var (
		pieces []conversation.Node
		links  int
		from   int
	)
	for _, at := range bareAddress.FindAllStringIndex(n.Text, -1) {
		start, end := at[0], at[0]+len(trimAddress(n.Text[at[0]:at[1]]))
		href, ok := conversation.SafeURL(n.Text[start:end])
		if !ok || !addressStartsWord(n.Text[:start]) {
			continue
		}
		if start > from {
			pieces = append(pieces, conversation.Node{Kind: conversation.NodeText, Text: n.Text[from:start]})
		}
		label := n.Text[start:end]
		pieces = append(pieces, conversation.Node{Kind: conversation.NodeLink, Href: href, Children: []conversation.Node{{Kind: conversation.NodeText, Text: label}}})
		links++
		from = end
	}
	if links == 0 {
		return nil
	}
	if from < len(n.Text) {
		pieces = append(pieces, conversation.Node{Kind: conversation.NodeText, Text: n.Text[from:]})
	}
	grow := len(pieces) + links - 1
	if grow > a.budget {
		return nil
	}
	a.budget -= grow
	return pieces
}

// addressStartsWord reports whether an address may start right after before: at the start of a text, after a space or an
// opening mark, and not in the middle of a word or of another address.
func addressStartsWord(before string) bool {
	r, size := utf8.DecodeLastRuneInString(before)
	if size == 0 {
		return true
	}
	return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("/.:@_-=?&%#+~", r)
}

// trimAddress is the address without the punctuation of the sentence that follows it: "https://a.example/x." ends at "x",
// "(https://a.example/y)" at "y", while "https://en.wikipedia.org/wiki/Go_(game)" keeps the bracket it opens.
func trimAddress(raw string) string {
	body := strings.TrimRight(raw, addressTail)
	tail := raw[len(body):]
	if i := strings.IndexByte(tail, ')'); i >= 0 && strings.Count(raw, "(") > strings.Count(body, ")") {
		tail = tail[i+1:]
	}
	return raw[:len(raw)-len(tail)]
}
