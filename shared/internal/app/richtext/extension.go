package richtext

import (
	"github.com/yuin/goldmark"
	gast "github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// The two Breans inline marks that CommonMark has no word for (09 §3.1): ||hidden text|| is a spoiler and ++text++ is
// underlined. Both are goldmark delimiter runs of exactly two characters, parsed like strikethrough: the opener must
// touch its words, a longer run or a single mark is plain text, and a mark with no partner stays literal.

// kindMarked is the goldmark node kind of a spoiler or underline span; goldmark registers kinds once, in a variable.
var kindMarked = gast.NewNodeKind("BreansMarked") //nolint:gochecknoglobals // registered once, never written

// markedSpan is a span between two delimiter pairs: a spoiler or an underline.
type markedSpan struct {
	gast.BaseInline
	// spoiler is true for ||...|| and false for ++...++.
	spoiler bool
}

func (n *markedSpan) Kind() gast.NodeKind { return kindMarked }

func (n *markedSpan) Dump(source []byte, level int) { gast.DumpHelper(n, source, level, nil, nil) }

// markDelimiters matches the pairs of one delimiter character.
type markDelimiters struct{ char byte }

func (p markDelimiters) IsDelimiter(b byte) bool { return b == p.char }

func (p markDelimiters) CanOpenCloser(opener, closer *parser.Delimiter) bool {
	return opener.Char == closer.Char
}

func (p markDelimiters) OnMatch(int) gast.Node { return &markedSpan{spoiler: p.char == '|'} }

// markParser is the inline parser of one delimiter character.
type markParser struct{ delimiters markDelimiters }

func (p markParser) Trigger() []byte { return []byte{p.delimiters.char} }

func (p markParser) Parse(_ gast.Node, block text.Reader, pc parser.Context) gast.Node {
	before := block.PrecendingCharacter()
	line, segment := block.PeekLine()
	node := parser.ScanDelimiter(line, before, 2, p.delimiters)
	if node == nil || node.OriginalLength != 2 || before == rune(p.delimiters.char) {
		return nil
	}
	node.Segment = segment.WithStop(segment.Start + node.OriginalLength)
	block.Advance(node.OriginalLength)
	pc.PushDelimiter(node)
	return node
}

func (p markParser) CloseBlock(gast.Node, parser.Context) {}

// breansMarks is the goldmark extension of the two marks.
type breansMarks struct{}

// Extend registers the parsers of "||" and "++" after the built-in inline parsers.
func (breansMarks) Extend(m goldmark.Markdown) {
	m.Parser().AddOptions(parser.WithInlineParsers(
		util.Prioritized(markParser{markDelimiters{'|'}}, 520),
		util.Prioritized(markParser{markDelimiters{'+'}}, 530),
	))
}
