package officedoc

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	// MaxPDFObjects bounds the numbers of the objects the cross-reference sections of a PDF file may name.
	MaxPDFObjects = 1_000_000
	// MaxPDFPages bounds the pages read from one PDF file.
	MaxPDFPages = 100_000
	// maxPDFWork bounds the reading of the text of one PDF file: the tokens of its content streams and the bytes of the strings
	// they show, a form counted each time it is drawn.
	maxPDFWork = 50_000_000
	// maxPDFFormDepth bounds forms drawn inside one another.
	maxPDFFormDepth = 12
	// maxPDFDraws bounds the forms drawn on one page, so forms that draw one another many times cannot multiply the work.
	maxPDFDraws = 2000
)

// ErrEncrypted is returned for an encrypted PDF file: its text is not read.
var ErrEncrypted = errors.New("officedoc: the PDF file is encrypted")

// ErrNoTextLayer is returned for a PDF file whose pages are images and hold no text: a scan.
var ErrNoTextLayer = errors.New("officedoc: the PDF file has no text layer, its pages are images (a scan)")

// ErrNoText is returned for a PDF file that has neither text nor images.
var ErrNoText = errors.New("officedoc: the PDF file has no text")

// ErrTextNotExtractable is returned for a PDF file whose text is set only in fonts that do not tell their characters (a
// composite font without a ToUnicode map): the codes are glyph numbers, not letters.
var ErrTextNotExtractable = errors.New("officedoc: the text of the PDF file is set in fonts without a map to characters")

// errPDFFault marks a fault met in reading a file, so the tests can tell it from a broken file.
var errPDFFault = errors.New("officedoc: a fault in reading the PDF file")

// PDFPage is the text of one page of a PDF file.
type PDFPage struct {
	// Number is the number of the page, from one.
	Number int
	// Text is the text of the page, a line where its baseline moves; empty for a page without text.
	Text string
	// Images reports that the page draws an image (a scanned page is one).
	Images bool
	// Unmapped is the number of the characters the page shows in a font that does not tell what they are.
	Unmapped int
	// Broken reports that a content stream or a form of the page did not decode or parse to its end: its text, if any, is
	// not whole.
	Broken bool
}

// PDF is the text of a PDF file by pages.
type PDF struct {
	Pages []PDFPage
}

// PDFLine is a line of a page a search found.
type PDFLine struct {
	Page int
	Text string
}

// ReadPDF reads the text of a PDF file page by page: the cross-reference tables and streams, object streams, the filters
// Flate (with predictors), LZW, ASCII85, ASCIIHex and RunLength, the text operators of the content streams and of forms, and
// the fonts by their ToUnicode maps, simple encodings and Differences. A file the tables do not lead through is searched for
// its objects. An encrypted file is ErrEncrypted; a file without text is ErrNoTextLayer (its pages are images),
// ErrTextNotExtractable (fonts that do not tell their characters) or ErrNoText. A broken file is ErrNotDocument, never a
// panic; the reading is bounded by MaxFileBytes, MaxUnpackedBytes, MaxPDFObjects, MaxPDFPages and MaxCellTextBytes.
func ReadPDF(data []byte) (doc *PDF, err error) {
	defer func() {
		// The bounds above stop every loop the reader knows of; a fault in reading a crafted file must still end as a broken
		// file, not as a crash of the program or the server that reads it.
		if r := recover(); r != nil {
			doc, err = nil, fmt.Errorf("%w: %w: %v", ErrNotDocument, errPDFFault, r)
		}
	}()
	d, err := openPDF(data)
	if err != nil {
		return nil, err
	}
	pages := d.pageList()
	if d.err != nil {
		return nil, d.err
	}
	if len(pages) == 0 {
		return nil, fmt.Errorf("%w: the file has no pages", ErrNotDocument)
	}
	doc = &PDF{Pages: make([]PDFPage, 0, len(pages))}
	images, unmapped, broken := false, false, false
	for i, pg := range pages {
		t := &pageText{d: d, drawing: map[*pdfStream]bool{}}
		content, bad := d.contents(pg.dict)
		if d.err != nil {
			return nil, d.err
		}
		if err := t.run(&pdfContent{data: content}, pg.res, identityMatrix, 0); err != nil {
			return nil, err
		}
		p := PDFPage{Number: i + 1, Text: t.finish(), Images: t.images, Unmapped: t.unmapped, Broken: bad || t.broken}
		images, unmapped, broken = images || p.Images, unmapped || p.Unmapped > 0, broken || p.Broken
		doc.Pages = append(doc.Pages, p)
	}
	if doc.TextPages() == 0 {
		switch {
		case unmapped:
			return nil, ErrTextNotExtractable
		case broken:
			// Text that did not decode is not a scan: the file is named broken, whatever images its pages draw.
			return nil, fmt.Errorf("%w: the content streams of the pages are broken", ErrNotDocument)
		case images:
			return nil, ErrNoTextLayer
		}
		return nil, ErrNoText
	}
	return doc, nil
}

// TextPages is the number of the pages that have text.
func (p *PDF) TextPages() int {
	n := 0
	for _, pg := range p.Pages {
		if pg.Text != "" {
			n++
		}
	}
	return n
}

// Blocks are the pages as numbered blocks, the number of a block the number of its page.
func (p *PDF) Blocks() []Block {
	out := make([]Block, len(p.Pages))
	for i, pg := range p.Pages {
		out[i] = Block{Number: pg.Number, Text: pg.Text}
	}
	return out
}

// Find searches the lines of every page for the needle, compared in the form of [Normalize]; it returns at most MaxHits
// lines and the number of all the lines found.
func (p *PDF) Find(needle string) (lines []PDFLine, total int) {
	n := Normalize(needle)
	for _, pg := range p.Pages {
		for line := range strings.SplitSeq(pg.Text, "\n") {
			if !contains(line, n) {
				continue
			}
			total++
			if len(lines) < MaxHits {
				lines = append(lines, PDFLine{Page: pg.Number, Text: line})
			}
		}
	}
	return lines, total
}

// pdfPage is a page object and the resources it uses, its own or inherited.
type pdfPage struct {
	dict, res pdfDict
}

// pageList is the pages in the order of the page tree; a file whose tree leads nowhere gives its page objects in the order
// of their numbers.
func (d *pdfDoc) pageList() []pdfPage {
	var out []pdfPage
	if root := dictOf(d.resolve(d.trailer["Root"])); root != nil {
		d.walkPages(root["Pages"], nil, 0, map[pdfRef]bool{}, &out)
	}
	if len(out) > 0 {
		return out
	}
	if !d.scanned {
		d.scan()
	}
	nums := make([]int, 0, len(d.found))
	for n := range d.found {
		nums = append(nums, n)
	}
	slices.Sort(nums)
	for _, n := range nums {
		if dict := dictOf(d.object(n)); dict != nil && nameOf(dict["Type"]) == "Page" && len(out) < MaxPDFPages {
			out = append(out, pdfPage{dict: dict, res: dictOf(d.resolve(dict["Resources"]))})
		}
	}
	return out
}

func (d *pdfDoc) walkPages(node any, inherited pdfDict, depth int, seen map[pdfRef]bool, out *[]pdfPage) {
	if len(*out) >= MaxPDFPages || depth > pdfMaxDepth {
		return
	}
	if ref, ok := node.(pdfRef); ok {
		if seen[ref] {
			return
		}
		seen[ref] = true
	}
	dict := dictOf(d.resolve(node))
	if dict == nil {
		return
	}
	res := dictOf(d.resolve(dict["Resources"]))
	if res == nil {
		res = inherited
	}
	if kids, ok := d.resolve(dict["Kids"]).(pdfArray); ok && nameOf(d.resolve(dict["Type"])) != "Page" {
		for _, k := range kids {
			d.walkPages(k, res, depth+1, seen, out)
		}
		return
	}
	*out = append(*out, pdfPage{dict: dict, res: res})
}

// contents is the content of a page: its streams joined, each use of a stream charged to the budget before the join. A
// stream that is missing or does not decode is left out, and broken says so.
func (d *pdfDoc) contents(page pdfDict) (data []byte, broken bool) {
	var parts [][]byte
	add := func(v any) {
		s, ok := d.resolve(v).(*pdfStream)
		if !ok {
			broken = true
			return
		}
		b, err := d.decode(s)
		if err != nil {
			broken = true
			return
		}
		parts = append(parts, b)
	}
	switch c := d.resolve(page["Contents"]).(type) {
	case nil:
		broken = page["Contents"] != nil // named, but not there
	case *pdfStream:
		add(c)
	case pdfArray:
		for _, v := range c {
			if d.err != nil {
				break
			}
			add(v)
		}
	default:
		broken = true
	}
	if d.err != nil {
		return nil, broken
	}
	return bytes.Join(parts, []byte("\n")), broken
}
