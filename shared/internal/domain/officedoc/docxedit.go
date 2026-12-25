package officedoc

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
)

// MaxEdits bounds the edits of one call of EditDocx.
const MaxEdits = 200

// DocxEdit is one change of the text of a Word document.
type DocxEdit struct {
	// Block limits the edit to one block of the body, numbered as ReadDocx numbers them (a paragraph with text or a row of a
	// table); zero means the whole document: the body, the headers and the footers.
	Block int
	// Find is the text to replace as it stands in one paragraph, exactly (case and spaces count): a tab of it is a tab of the
	// document and a line break a line break, and it never runs over a picture, a field or a page break; every place it stands in
	// the scope of the edit is replaced. Empty with a Block replaces the whole text of that paragraph.
	Find string
	// Text is the new text; a line break of it becomes a line break of the document and a tab a tab. Empty removes what Find found.
	Text string
}

// EditResult tells what one edit changed.
type EditResult struct {
	// Count is the number of places replaced, the whole text of a block counted as one.
	Count int
	// Blocks are the numbers of the blocks of the body the edit changed, ascending, each once.
	Blocks []int
	// Others is the number of places replaced in the headers and the footers.
	Others int
}

// EditFault says why an edit cannot be applied.
type EditFault int

const (
	// EditNoTarget is an edit with neither a block nor a text to find.
	EditNoTarget EditFault = iota + 1
	// EditNoBlock is an edit whose block the document does not have.
	EditNoBlock
	// EditRow is an edit that would replace the whole text of a row of a table: a row is changed by the text it holds.
	EditRow
	// EditNotFound is an edit whose text stands nowhere in its scope.
	EditNotFound
)

// EditError is the refusal of an edit; nothing is made when one edit is refused.
type EditError struct {
	// Index is the place of the edit in the list, from zero.
	Index int
	// Fault says why.
	Fault EditFault
	// Blocks is the number of blocks of the document.
	Blocks int
}

func (e *EditError) Error() string {
	return fmt.Sprintf("officedoc: edit %d cannot be applied (fault %d, the document has %d blocks)", e.Index+1, e.Fault, e.Blocks)
}

// EditDocx makes a new Word document from an existing one with the edits applied in their order, each on the text the earlier
// ones left; the numbers of the blocks are those of the original document. A replaced text takes the formatting of the run it
// begins in; the properties of the paragraph (its style, numbering, alignment) stay, and so does every other part of the
// package: styles, headers and footers the edits do not touch, pictures, relationships. A whole paragraph replaced keeps its
// pictures and fields; its tabs and line breaks give way to those of the new text, a page break stays.
//
// A document with macros is refused with [ErrMacros], one with a part whose name is unsafe as a path with [ErrUnsafePart]; an
// edit that cannot be applied with an [*EditError], and then nothing is made.
func EditDocx(data []byte, edits []DocxEdit) ([]byte, []EditResult, error) {
	if len(edits) == 0 || len(edits) > MaxEdits {
		return nil, nil, fmt.Errorf("%w: from 1 to %d edits, given %d", ErrSource, MaxEdits, len(edits))
	}
	a, err := openArchive(data)
	if err != nil {
		return nil, nil, err
	}
	if a.file("word/document.xml") == nil {
		return nil, nil, fmt.Errorf("%w: no word/document.xml", ErrNotDocument)
	}
	if err := checkFillable(a); err != nil {
		return nil, nil, err
	}
	budget := MaxMadeBytes
	var parts []*editPart
	for _, name := range templateParts(a) {
		raw, _, err := a.read(name)
		if err != nil {
			return nil, nil, err
		}
		if budget -= len(raw); budget < 0 {
			return nil, nil, fmt.Errorf("%w: the parts with text are larger than %d bytes", ErrResultTooLarge, MaxMadeBytes)
		}
		p, err := newEditPart(name, raw)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		parts = append(parts, p)
	}
	body := parts[0] // templateParts puts the body first
	results := make([]EditResult, len(edits))
	for i, e := range edits {
		e.Find = strings.NewReplacer(markBreak, "", markTab, "", sepBarrier, "").Replace(e.Find)
		fail := func(f EditFault) error { return &EditError{Index: i, Fault: f, Blocks: len(body.spans)} }
		// Every place a text is written takes its bound from the budget before anything is written: a short text found many times
		// with a long new text cannot unfold past MaxMadeBytes.
		take := func(places int) error {
			if budget -= places * (fillCost(e.Text, 16) + 64); budget < 0 {
				return fmt.Errorf("%w: the new texts unfold to more than %d bytes", ErrResultTooLarge, MaxMadeBytes)
			}
			return nil
		}
		switch {
		case e.Block < 0 || e.Block > len(body.spans):
			return nil, nil, fail(EditNoBlock)
		case e.Block == 0 && e.Find == "":
			return nil, nil, fail(EditNoTarget)
		case e.Block > 0 && e.Find == "":
			span := body.spans[e.Block-1]
			if span.row {
				return nil, nil, fail(EditRow)
			}
			if err := take(1); err != nil {
				return nil, nil, err
			}
			if !body.replaceWhole(span, e.Text) {
				return nil, nil, fail(EditNotFound)
			}
			results[i] = EditResult{Count: 1, Blocks: []int{e.Block}}
		case e.Block > 0:
			span := body.spans[e.Block-1]
			found := body.find(e.Find, &span)
			n := countFound(found)
			if n == 0 {
				return nil, nil, fail(EditNotFound)
			}
			if err := take(n); err != nil {
				return nil, nil, err
			}
			body.apply(found, e.Text)
			results[i] = EditResult{Count: n, Blocks: []int{e.Block}}
		default:
			found := make([][]paraFound, len(parts))
			for k, p := range parts {
				found[k] = p.find(e.Find, nil)
				n := countFound(found[k])
				results[i].Count += n
				if p != body {
					results[i].Others += n
				}
			}
			if results[i].Count == 0 {
				return nil, nil, fail(EditNotFound)
			}
			if err := take(results[i].Count); err != nil {
				return nil, nil, err
			}
			for k, p := range parts {
				p.apply(found[k], e.Text)
			}
			for b := range body.changed {
				results[i].Blocks = append(results[i].Blocks, b)
			}
			slices.Sort(results[i].Blocks)
		}
		body.changed = nil
	}
	changed := map[string][]byte{}
	for _, p := range parts {
		if slices.Contains(p.touched, true) || len(p.cuts) > 0 {
			changed[p.name] = writeNodes(p.raw, p.nodes, p.texts, p.touched, p.cuts)
		}
	}
	packed, err := repack(a, changed)
	if err != nil {
		return nil, nil, err
	}
	return packed, results, nil
}

// editPart is one part of a document while it is edited: its text nodes and their texts as the edits leave them.
type editPart struct {
	name    string
	raw     []byte
	nodes   []textNode
	paras   []paraNodes
	texts   []string
	touched []bool
	cuts    []byteSpan
	cutAt   map[int]bool // the starts of the cuts, each cut once
	seps    []runSep     // what stands in the runs between the text nodes: tabs, line breaks, pictures, page breaks
	spans   []blockSpan
	changed map[int]bool // the blocks the edit being applied changed
}

func newEditPart(name string, raw []byte) (*editPart, error) {
	nodes, paras, err := scanPart(raw)
	if err != nil {
		return nil, err
	}
	p := &editPart{name: name, raw: raw, nodes: nodes, paras: paras, texts: make([]string, len(nodes)), touched: make([]bool, len(nodes))}
	for i, n := range nodes {
		p.texts[i] = n.text
	}
	if p.seps, err = runSeps(raw); err != nil {
		return nil, err
	}
	if name == "word/document.xml" {
		if _, p.spans, err = parseBodySpans(raw, nil); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// inSpan reports whether the node i lies inside span.
func (p *editPart) inSpan(i int, span blockSpan) bool {
	return p.nodes[i].tagStart >= span.start && p.nodes[i].tagStart < span.end
}

// blockOf returns the number of the block of the body the node i lies in, zero when it lies in none.
func (p *editPart) blockOf(i int) int {
	at := p.nodes[i].tagStart
	k := sort.Search(len(p.spans), func(k int) bool { return p.spans[k].end > at })
	if k < len(p.spans) && p.spans[k].start <= at {
		return k + 1
	}
	return 0
}

// paraFound is one paragraph of a part with the places a text was found in it: its text as the search saw it, where each of its
// text nodes begins in that text, the separators between them, and the starts of the places.
type paraFound struct {
	para   paraNodes
	joined string
	starts []int
	gaps   [][]int // the separators (indexes in seps) standing before each node after the first
	at     []int
	size   int // the length of the text found
}

// countFound is the number of places in found.
func countFound(found []paraFound) int {
	n := 0
	for _, f := range found {
		n += len(f.at)
	}
	return n
}

// find finds every place find stands in a paragraph of the part — of the span when one is given. The text of a paragraph is its text
// nodes with what stands between them in the runs: a tab as "\t", a line break as "\n", a non-breaking hyphen as "-", and anything
// else (a picture, a field, a page break, a text box) as a barrier no text matches. A place begins and ends inside text nodes.
func (p *editPart) find(find string, span *blockSpan) []paraFound {
	var out []paraFound
	for _, para := range p.paras {
		if len(para) == 0 || (span != nil && !p.inSpan(para[0], *span)) {
			continue
		}
		f := paraFound{para: para, starts: make([]int, len(para)), gaps: make([][]int, len(para)), size: len(find)}
		var b strings.Builder
		next := 0 // the first separator not yet passed
		for i, idx := range para {
			if i > 0 {
				from, to := p.nodes[para[i-1]].contentEnd, p.nodes[idx].tagStart
				for next < len(p.seps) && p.seps[next].span.start < from {
					next++
				}
				barrier := false
				for k := next; k < len(p.seps) && p.seps[k].span.start < to; k++ {
					if p.cutAt[p.seps[k].span.start] {
						continue // an earlier edit of this call took it away: it stands nowhere now
					}
					f.gaps[i] = append(f.gaps[i], k)
					barrier = barrier || p.seps[k].barrier
				}
				if barrier {
					b.WriteString(sepBarrier)
				} else {
					for _, k := range f.gaps[i] {
						b.WriteByte(p.seps[k].char)
					}
				}
			}
			f.starts[i] = b.Len()
			b.WriteString(p.texts[idx])
		}
		f.joined = b.String()
		inText := func(off int) bool {
			k := nodeAt(f.starts, off)
			return off >= f.starts[k] && off < f.starts[k]+len(p.texts[para[k]])
		}
		for at := 0; at <= len(f.joined)-len(find); {
			k := strings.Index(f.joined[at:], find)
			if k < 0 {
				break
			}
			start := at + k
			if inText(start) && inText(start+len(find)-1) {
				f.at = append(f.at, start)
				at = start + len(find)
				continue
			}
			at = start + 1
		}
		if len(f.at) > 0 {
			out = append(out, f)
		}
	}
	return out
}

// apply writes text at the places found, each node of a paragraph built once: the text of a place goes into the node it begins in,
// with the formatting of that run, the rest of the place leaves its nodes, and the tabs and line breaks inside it are cut. The places
// are in order and do not overlap, so one pass over the nodes and the places does it.
func (p *editPart) apply(found []paraFound, text string) {
	value := markValue(text)
	for _, f := range found {
		first := 0 // the first place that does not end before the node
		for k, idx := range f.para {
			ns, ne := f.starts[k], f.starts[k]+len(p.texts[idx])
			for first < len(f.at) && f.at[first]+f.size <= ns {
				first++
			}
			if k > 0 && first < len(f.at) && f.at[first] < ns {
				// A place runs over the separators before this node: they go with it.
				for _, s := range f.gaps[k] {
					p.cut(p.seps[s].span)
				}
			}
			if first >= len(f.at) || f.at[first] >= ne {
				continue
			}
			var b strings.Builder
			b.Grow(ne - ns + len(value))
			pos := ns
			for j := first; j < len(f.at) && f.at[j] < ne; j++ {
				if start := f.at[j]; start >= ns {
					b.WriteString(f.joined[pos:start])
					b.WriteString(value)
				}
				pos = min(f.at[j]+f.size, ne)
			}
			b.WriteString(f.joined[pos:ne])
			p.texts[idx] = b.String()
			p.touched[idx] = true
			if p.spans != nil {
				if n := p.blockOf(idx); n > 0 {
					if p.changed == nil {
						p.changed = map[int]bool{}
					}
					p.changed[n] = true
				}
			}
		}
	}
}

// replaceWhole gives the whole text of the paragraph of span to text: the first text node of the paragraph takes it, its other
// text nodes are emptied, and the tabs and line breaks of its runs are cut. A text box inside the paragraph, a paragraph of its own,
// keeps its text, and a picture or a page break stays. It reports false for a paragraph without a text node of its own.
func (p *editPart) replaceWhole(span blockSpan, text string) bool {
	var own paraNodes // the paragraph of the block: the first one with a text node in the span, the text boxes come after it
	for _, para := range p.paras {
		if len(para) > 0 && p.inSpan(para[0], span) {
			own = para
			break
		}
	}
	if len(own) == 0 {
		return false
	}
	for i, idx := range own {
		p.texts[idx] = ""
		if i == 0 {
			p.texts[idx] = markValue(text)
		}
		p.touched[idx] = true
	}
	for _, s := range p.seps {
		if !s.barrier && !s.nested && s.span.start >= span.start && s.span.end <= span.end {
			p.cut(s.span)
		}
	}
	return true
}

// cut leaves the bytes of s out of the part when it is written, once.
func (p *editPart) cut(s byteSpan) {
	if p.cutAt == nil {
		p.cutAt = map[int]bool{}
	}
	if !p.cutAt[s.start] {
		p.cutAt[s.start] = true
		p.cuts = append(p.cuts, s)
	}
}

// sepBarrier stands in the text of a paragraph for what no text matches: a picture, a field, a page break, a text box.
const sepBarrier = "\x02"

// runSep is an element that stands in a run beside its text nodes: a tab, a line break or a non-breaking hyphen, which a text
// matches by its char and a whole paragraph replaced gives up, or a barrier, which stays.
type runSep struct {
	span    byteSpan
	char    byte
	barrier bool
	nested  bool // it stands inside a barrier: in a text box of a picture
}

// runSeps finds, in the order of the part and outside the fallback content, the elements that stand in runs beside their text: the
// run properties, the text, deleted text and the marks Word leaves for its own layout are none of them.
func runSeps(raw []byte) ([]runSep, error) {
	d := xml.NewDecoder(bytes.NewReader(raw))
	var (
		out      []runSep
		stack    []xml.Name
		opens    [][2]int // the elements being read: their index in out and the depth of the stack they were opened at
		fallback int
	)
	for {
		before := int(d.InputOffset())
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrNotDocument, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Space == nsMC && t.Name.Local == "Fallback" {
				fallback++
			}
			parent := xml.Name{}
			if len(stack) > 0 {
				parent = stack[len(stack)-1]
			}
			stack = append(stack, t.Name)
			if fallback > 0 || parent.Space != nsW || parent.Local != "r" {
				continue
			}
			sep := runSep{span: byteSpan{start: before}}
			for _, o := range opens {
				sep.nested = sep.nested || out[o[0]].barrier
			}
			switch {
			case t.Name.Space != nsW:
				sep.barrier = true
			case t.Name.Local == "rPr" || t.Name.Local == "t" || t.Name.Local == "delText" || t.Name.Local == "lastRenderedPageBreak" || t.Name.Local == "softHyphen":
				continue
			case t.Name.Local == "tab":
				sep.char = '\t'
			case t.Name.Local == "cr":
				sep.char = '\n'
			case t.Name.Local == "noBreakHyphen":
				sep.char = '-'
			case t.Name.Local == "br":
				if kind := attr(t, "type"); kind != "" && kind != "textWrapping" {
					sep.barrier = true // a break of a page or a column
				} else {
					sep.char = '\n'
				}
			default:
				sep.barrier = true
			}
			out = append(out, sep)
			opens = append(opens, [2]int{len(out) - 1, len(stack)})
		case xml.EndElement:
			// A picture holds a text box with runs of its own: their separators are read too, inside the span of the picture.
			if n := len(opens); n > 0 && opens[n-1][1] == len(stack) {
				out[opens[n-1][0]].span.end = int(d.InputOffset())
				opens = opens[:n-1]
			}
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			if t.Name.Space == nsMC && t.Name.Local == "Fallback" {
				fallback--
			}
		}
	}
}
