package officedoc

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

const (
	nsW  = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	nsMC = "http://schemas.openxmlformats.org/markup-compatibility/2006"
)

// Block is one numbered unit of a Word document as the agent reads it: a paragraph that has text, or one row of a table.
// Numbers start at one and follow the order of the document; an empty paragraph has no number.
type Block struct {
	// Number is the place of the block in the document, from one.
	Number int
	// Text is the block as a line of text: "# …" for a heading (one "#" per level), "| cell | cell |" for a table row
	// (the paragraphs of a cell joined by a space), the text of the paragraph otherwise, with its tabs and line breaks.
	Text string
	// Heading is the level of a heading paragraph, zero for any other block.
	Heading int
	// Row reports a row of a table.
	Row bool
}

// Document is the text of a Word document as numbered blocks.
type Document struct {
	Blocks []Block
	// Tables is the number of tables at the top level of the body.
	Tables int
}

// ReadDocx reads the body of a Word document (word/document.xml) as numbered blocks. Headings are found by the style of the
// paragraph (Heading N, its Russian name with N, Title, or an outline level). Footnotes, headers, footers, comments, text boxes of the
// fallback form and deleted text of tracked changes are not read.
func ReadDocx(data []byte) (Document, error) {
	a, err := openArchive(data)
	if err != nil {
		return Document{}, err
	}
	body, ok, err := a.read("word/document.xml")
	if err != nil {
		return Document{}, err
	}
	if !ok {
		return Document{}, fmt.Errorf("%w: no word/document.xml", ErrNotDocument)
	}
	styles := map[string]int{}
	if raw, ok, err := a.read("word/styles.xml"); err != nil {
		return Document{}, err
	} else if ok {
		styles = headingStyles(raw)
	}
	return parseBody(body, styles)
}

var headingName = regexp.MustCompile(`(?i)^(heading|заголовок)\s*([1-9])$`)

// headingLevel reads a heading level from the id or the name of a style.
func headingLevel(name string) int {
	name = strings.TrimSpace(name)
	if m := headingName.FindStringSubmatch(name); m != nil {
		n, _ := strconv.Atoi(m[2])
		return n
	}
	switch strings.ToLower(name) {
	case "title", "название", "заголовок":
		return 1
	}
	return 0
}

// headingStyles maps the id of each paragraph style that is a heading to its level.
func headingStyles(raw []byte) map[string]int {
	out := map[string]int{}
	d := xml.NewDecoder(bytes.NewReader(raw))
	var id string
	level := 0
	inStyle := false
	for {
		tok, err := d.Token()
		if err != nil {
			return out
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Space != nsW {
				continue
			}
			switch t.Name.Local {
			case "style":
				inStyle, id, level = attr(t, "type") == "paragraph", attr(t, "styleId"), headingLevel(attr(t, "styleId"))
			case "name":
				if inStyle && level == 0 {
					level = headingLevel(attr(t, "val"))
				}
			case "outlineLvl":
				if inStyle && level == 0 {
					if n, err := strconv.Atoi(attr(t, "val")); err == nil && n >= 0 && n < 9 {
						level = n + 1
					}
				}
			}
		case xml.EndElement:
			if t.Name.Space == nsW && t.Name.Local == "style" {
				if inStyle && id != "" && level > 0 {
					out[id] = level
				}
				inStyle = false
			}
		}
	}
}

// attr returns the value of the attribute of the given local name.
func attr(e xml.StartElement, local string) string {
	for _, a := range e.Attr {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

// blockSpan is where a block of the body stands in word/document.xml: the bytes from the start tag of its paragraph, or of its
// row of a table, to the end of its end tag.
type blockSpan struct {
	start, end int
	row        bool
}

// bodyWalker follows the body of a document element by element.
type bodyWalker struct {
	styles   map[string]int
	doc      Document
	spans    []blockSpan
	before   int // the offset of the token being walked
	after    int // the offset right after it
	open     int // the start of the paragraph or row of the block being read
	tbl      int
	p        int
	run      int
	fallback int
	inPPr    bool
	text     strings.Builder
	level    int
	cell     []string
	row      []string
}

func parseBody(raw []byte, styles map[string]int) (Document, error) {
	doc, _, err := parseBodySpans(raw, styles)
	return doc, err
}

// parseBodySpans reads the body as parseBody does and also tells where each block stands in raw, in the order of the blocks.
func parseBodySpans(raw []byte, styles map[string]int) (Document, []blockSpan, error) {
	w := &bodyWalker{styles: styles}
	d := xml.NewDecoder(bytes.NewReader(raw))
	for {
		w.before = int(d.InputOffset())
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Document{}, nil, fmt.Errorf("%w: word/document.xml: %w", ErrNotDocument, err)
		}
		w.after = int(d.InputOffset())
		switch t := tok.(type) {
		case xml.StartElement:
			if err := w.start(d, t); err != nil {
				return Document{}, nil, err
			}
		case xml.EndElement:
			w.end(t)
		}
	}
	return w.doc, w.spans, nil
}

func (w *bodyWalker) start(d *xml.Decoder, t xml.StartElement) error {
	if t.Name.Space == nsMC && t.Name.Local == "Fallback" {
		w.fallback++
		return nil
	}
	if t.Name.Space != nsW || w.fallback > 0 {
		return nil
	}
	switch t.Name.Local {
	case "tbl":
		w.tbl++
		if w.tbl == 1 && w.p == 0 {
			w.doc.Tables++
		}
	case "tr":
		if w.tbl == 1 {
			w.row = w.row[:0]
			w.open = w.before
		}
	case "tc":
		if w.tbl == 1 {
			w.cell = w.cell[:0]
		}
	case "p":
		w.p++
		if w.p == 1 {
			w.text.Reset()
			w.level = 0
			if w.tbl == 0 {
				w.open = w.before
			}
		} else {
			w.text.WriteByte(' ')
		}
	case "pPr":
		w.inPPr = true
	case "pStyle":
		if w.inPPr && w.p == 1 && w.level == 0 {
			if lv, ok := w.styles[attr(t, "val")]; ok {
				w.level = lv
			} else {
				w.level = headingLevel(attr(t, "val"))
			}
		}
	case "outlineLvl":
		if w.inPPr && w.p == 1 {
			if n, err := strconv.Atoi(attr(t, "val")); err == nil && n >= 0 && n < 9 {
				w.level = n + 1
			}
		}
	case "r":
		w.run++
	case "t":
		if w.p > 0 {
			var s string
			if err := d.DecodeElement(&s, &t); err != nil {
				return fmt.Errorf("%w: word/document.xml: %w", ErrNotDocument, err)
			}
			w.text.WriteString(s)
		}
	case "tab":
		if w.run > 0 && w.p > 0 {
			w.text.WriteByte('\t')
		}
	case "br", "cr":
		if w.run > 0 && w.p > 0 {
			w.text.WriteByte('\n')
		}
	case "noBreakHyphen":
		if w.run > 0 && w.p > 0 {
			w.text.WriteByte('-')
		}
	}
	return nil
}

func (w *bodyWalker) end(t xml.EndElement) {
	if t.Name.Space == nsMC && t.Name.Local == "Fallback" {
		w.fallback--
		return
	}
	if t.Name.Space != nsW || w.fallback > 0 {
		return
	}
	switch t.Name.Local {
	case "pPr":
		w.inPPr = false
	case "r":
		w.run--
	case "p":
		w.p--
		if w.p > 0 {
			return
		}
		text := w.text.String()
		if strings.TrimSpace(text) == "" {
			return
		}
		if w.tbl > 0 {
			w.cell = append(w.cell, strings.Join(strings.Fields(text), " "))
			return
		}
		b := Block{Text: text, Heading: w.level}
		if w.level > 0 {
			b.Text = strings.Repeat("#", min(w.level, 6)) + " " + strings.TrimSpace(strings.ReplaceAll(text, "\n", " "))
		}
		w.add(b)
	case "tc":
		if w.tbl == 1 {
			w.row = append(w.row, strings.ReplaceAll(strings.Join(w.cell, " "), "|", "\\|"))
		}
	case "tr":
		if w.tbl == 1 && strings.TrimSpace(strings.Join(w.row, "")) != "" {
			w.add(Block{Text: "| " + strings.Join(w.row, " | ") + " |", Row: true})
		}
	case "tbl":
		w.tbl--
	}
}

func (w *bodyWalker) add(b Block) {
	b.Number = len(w.doc.Blocks) + 1
	w.doc.Blocks = append(w.doc.Blocks, b)
	w.spans = append(w.spans, blockSpan{start: w.open, end: w.after, row: b.Row})
}

// From returns the blocks from the block with the given number on.
func (d Document) From(number int) []Block {
	if number < 1 || number > len(d.Blocks) {
		return nil
	}
	return d.Blocks[number-1:]
}

// Find returns the blocks whose text holds the needle, compared in the form of [Normalize].
func (d Document) Find(needle string) []Block {
	n := Normalize(needle)
	var out []Block
	for _, b := range d.Blocks {
		if contains(b.Text, n) {
			out = append(out, b)
		}
	}
	return out
}
