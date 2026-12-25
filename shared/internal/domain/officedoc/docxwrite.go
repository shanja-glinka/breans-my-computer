package officedoc

import (
	"archive/zip"
	"bytes"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Made tells what a new document holds.
type Made struct {
	// Paragraphs counts the paragraphs with text, headings and list items among them.
	Paragraphs int
	// Tables counts the tables.
	Tables int
}

// span is a piece of the text of a paragraph with its emphasis.
type span struct {
	text         string
	bold, italic bool
}

// block is one block of a new document.
type block struct {
	kind   string // "p", "h", "table"
	level  int
	spans  []span
	rows   [][][]span
	header bool
	indent bool
}

// DocxFromMarkdown makes a new Word document from simple Markdown: headings "#", "##" and "###" (deeper ones as the
// third level), paragraphs separated by an empty line, items of bulleted ("- ", "* ", "+ ") and numbered ("1. ") lists as
// paragraphs with their marker, tables of rows "| a | b |" (a row of dashes after the first row makes it a bold header) with
// borders, and **bold** and *italic* inside a line. Other Markdown stays as text.
func DocxFromMarkdown(src string) ([]byte, Made, error) {
	if len(src) > MaxTextSourceBytes {
		return nil, Made{}, fmt.Errorf("%w: the text is %d bytes, at most %d", ErrTooLarge, len(src), MaxTextSourceBytes)
	}
	if !utf8.ValidString(src) {
		return nil, Made{}, fmt.Errorf("%w: the text is not UTF-8", ErrSource)
	}
	return packDocx(markdownBlocks(src))
}

// DocxFromPlain makes a new Word document from plain text: an empty line separates paragraphs, and a line break inside a
// paragraph stays a line break.
func DocxFromPlain(src string) ([]byte, Made, error) {
	if len(src) > MaxTextSourceBytes {
		return nil, Made{}, fmt.Errorf("%w: the text is %d bytes, at most %d", ErrTooLarge, len(src), MaxTextSourceBytes)
	}
	if !utf8.ValidString(src) {
		return nil, Made{}, fmt.Errorf("%w: the text is not UTF-8", ErrSource)
	}
	var blocks []block
	var lines []string
	flush := func() {
		if len(lines) > 0 {
			blocks = append(blocks, block{kind: "p", spans: []span{{text: strings.Join(lines, "\n")}}})
			lines = nil
		}
	}
	for line := range strings.SplitSeq(strings.ReplaceAll(strings.TrimPrefix(src, "\ufeff"), "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		lines = append(lines, strings.TrimRight(line, " \t\r"))
	}
	flush()
	return packDocx(blocks)
}

func markdownBlocks(src string) []block {
	var (
		blocks []block
		para   []string
		table  []string
		fence  bool
	)
	flushPara := func() {
		if len(para) > 0 {
			blocks = append(blocks, block{kind: "p", spans: parseInline(strings.Join(para, " "))})
			para = nil
		}
	}
	flushTable := func() {
		if len(table) > 0 {
			blocks = append(blocks, tableBlock(table))
			table = nil
		}
	}
	for raw := range strings.SplitSeq(strings.ReplaceAll(strings.TrimPrefix(src, "\ufeff"), "\r\n", "\n"), "\n") {
		line := strings.TrimRight(raw, " \t\r")
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "```") {
			flushPara()
			flushTable()
			fence = !fence
			continue
		}
		if fence {
			blocks = append(blocks, block{kind: "p", spans: []span{{text: line}}})
			continue
		}
		if strings.HasPrefix(trim, "|") {
			flushPara()
			table = append(table, trim)
			continue
		}
		flushTable()
		switch {
		case trim == "":
			flushPara()
		case strings.HasPrefix(trim, "#"):
			level := len(trim) - len(strings.TrimLeft(trim, "#"))
			rest := strings.TrimSpace(trim[level:])
			if level > 6 || (rest != "" && !strings.HasPrefix(trim[level:], " ")) {
				para = append(para, trim)
				continue
			}
			flushPara()
			blocks = append(blocks, block{kind: "h", level: min(level, 3), spans: parseInline(strings.TrimRight(rest, "# "))})
		case trim == "---" || trim == "***" || trim == "___":
			flushPara()
		case strings.HasPrefix(trim, "- ") || strings.HasPrefix(trim, "* ") || strings.HasPrefix(trim, "+ "):
			flushPara()
			blocks = append(blocks, block{kind: "p", indent: true, spans: append([]span{{text: "• "}}, parseInline(strings.TrimSpace(trim[2:]))...)})
		case numbered(trim) > 0:
			flushPara()
			n := numbered(trim)
			blocks = append(blocks, block{kind: "p", indent: true, spans: append([]span{{text: trim[:n] + " "}}, parseInline(strings.TrimSpace(trim[n:]))...)})
		case strings.HasPrefix(trim, ">"):
			para = append(para, strings.TrimSpace(strings.TrimPrefix(trim, ">")))
		default:
			para = append(para, trim)
		}
	}
	flushPara()
	flushTable()
	return blocks
}

// numbered returns the length of the marker "12." or "12)" of a numbered list item followed by a space, or zero.
func numbered(s string) int {
	i := 0
	for i < len(s) && i < 9 && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 || i+1 >= len(s) || (s[i] != '.' && s[i] != ')') || s[i+1] != ' ' {
		return 0
	}
	return i + 1
}

// tableBlock turns rows "| a | b |" into a table; a row of dashes after the first row marks the first row as a header and
// is not a row itself.
func tableBlock(lines []string) block {
	b := block{kind: "table"}
	for i, line := range lines {
		cells := splitRow(line)
		if i == 1 && separatorRow(cells) {
			b.header = true
			continue
		}
		row := make([][]span, len(cells))
		for j, c := range cells {
			row[j] = parseInline(c)
		}
		b.rows = append(b.rows, row)
	}
	return b
}

// splitRow splits a table row on the bars that are not escaped with a backslash.
func splitRow(line string) []string {
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(line, "|")
	if strings.HasSuffix(line, "|") && !strings.HasSuffix(line, "\\|") {
		line = line[:len(line)-1]
	}
	var cells []string
	var cur strings.Builder
	for i := 0; i < len(line); i++ {
		if line[i] == '\\' && i+1 < len(line) && line[i+1] == '|' {
			cur.WriteByte('|')
			i++
			continue
		}
		if line[i] == '|' {
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(line[i])
	}
	return append(cells, strings.TrimSpace(cur.String()))
}

func separatorRow(cells []string) bool {
	for _, c := range cells {
		c = strings.Trim(c, ": ")
		if c == "" || strings.Trim(c, "-") != "" {
			return false
		}
	}
	return len(cells) > 0
}

// parseInline splits a line into spans by **bold** and *italic*; a mark without its pair stays as text, and a backslash
// keeps the next mark character as text.
func parseInline(s string) []span {
	var out []span
	inline(s, false, false, &out)
	return out
}

func inline(s string, bold, italic bool, out *[]span) {
	var buf strings.Builder
	flush := func() {
		if buf.Len() > 0 {
			*out = append(*out, span{text: buf.String(), bold: bold, italic: italic})
			buf.Reset()
		}
	}
	for i := 0; i < len(s); {
		switch {
		case s[i] == '\\' && i+1 < len(s) && strings.IndexByte("*_|\\#", s[i+1]) >= 0:
			buf.WriteByte(s[i+1])
			i += 2
			continue
		case strings.HasPrefix(s[i:], "**"):
			if j := strings.Index(s[i+2:], "**"); j > 0 {
				flush()
				inline(s[i+2:i+2+j], true, italic, out)
				i += j + 4
				continue
			}
		case s[i] == '*' && i+1 < len(s) && s[i+1] != ' ':
			if j := strings.IndexByte(s[i+1:], '*'); j > 0 && s[i+j] != ' ' {
				flush()
				inline(s[i+1:i+1+j], bold, true, out)
				i += j + 2
				continue
			}
		}
		buf.WriteByte(s[i])
		i++
	}
	flush()
}

// fixedTime is the time the parts of a new package carry: the package never reads a clock.
var fixedTime = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) //nolint:gochecknoglobals // a constant value of a struct type

// spansLen is the length of runsXML(spans, bold), counted without writing it.
func spansLen(spans []span, bold bool) int {
	n := 0
	for _, s := range spans {
		rpr := 0
		if s.bold || bold {
			rpr += len("<w:b/>")
		}
		if s.italic {
			rpr += len("<w:i/>")
		}
		if rpr > 0 {
			rpr += len("<w:rPr></w:rPr>")
		}
		for i, line := range strings.Split(s.text, "\n") {
			if i > 0 {
				n += len("<w:r><w:br/></w:r>") + rpr
			}
			if line != "" {
				n += len("<w:r><w:t xml:space=\"preserve\"></w:t></w:r>") + rpr + xmlTextLen(line)
			}
		}
	}
	return n
}

// blockLen is at most the length of the XML of a block: a table counts every cell of every row, the cells a short row is padded
// with among them.
func blockLen(b block) int {
	const (
		paragraph = len("<w:p><w:pPr><w:pStyle w:val=\"Heading3\"/><w:ind w:left=\"360\" w:hanging=\"360\"/></w:pPr></w:p>")
		cell      = len("<w:tc><w:tcPr><w:tcW w:w=\"9355\" w:type=\"dxa\"/></w:tcPr><w:p></w:p></w:tc>")
		gridCol   = len("<w:gridCol w:w=\"9355\"/>")
		table     = 1024
	)
	if b.kind != "table" {
		return paragraph + spansLen(b.spans, false)
	}
	cols := 0
	for _, r := range b.rows {
		cols = max(cols, len(r))
	}
	n := table + cols*gridCol
	for _, r := range b.rows {
		if n += len("<w:tr></w:tr>") + cols*cell; n > MaxMadeBytes {
			return n
		}
		for _, c := range r {
			n += spansLen(c, b.header)
		}
	}
	return n
}

func packDocx(blocks []block) ([]byte, Made, error) {
	// The size of the document is counted before any of it is written (MaxMadeBytes).
	size := len(docxStyles) + 1024
	for _, b := range blocks {
		if size += blockLen(b); size > MaxMadeBytes {
			return nil, Made{}, fmt.Errorf("%w: the document would take more than %d bytes", ErrResultTooLarge, MaxMadeBytes)
		}
	}
	var body strings.Builder
	body.Grow(size)
	var made Made
	for i, b := range blocks {
		switch b.kind {
		case "h":
			fmt.Fprintf(&body, "<w:p><w:pPr><w:pStyle w:val=\"Heading%d\"/></w:pPr>%s</w:p>", b.level, runsXML(b.spans, false))
			made.Paragraphs++
		case "p":
			ppr := ""
			if b.indent {
				ppr = "<w:pPr><w:ind w:left=\"360\" w:hanging=\"360\"/></w:pPr>"
			}
			body.WriteString("<w:p>" + ppr + runsXML(b.spans, false) + "</w:p>")
			made.Paragraphs++
		case "table":
			if len(b.rows) == 0 {
				continue
			}
			body.WriteString(tableXML(b))
			made.Tables++
			if i == len(blocks)-1 || blocks[i+1].kind == "table" {
				body.WriteString("<w:p/>")
			}
		}
	}
	if len(blocks) == 0 {
		body.WriteString("<w:p/>")
	}
	document := xmlHeader + "<w:document xmlns:w=\"" + nsW + "\" xmlns:r=\"" + nsR + "\"><w:body>" + body.String() +
		"<w:sectPr><w:pgSz w:w=\"11906\" w:h=\"16838\"/><w:pgMar w:top=\"1134\" w:right=\"850\" w:bottom=\"1134\" w:left=\"1701\" w:header=\"708\" w:footer=\"708\" w:gutter=\"0\"/></w:sectPr></w:body></w:document>"
	packed, err := pack([]part{
		{"[Content_Types].xml", docxContentTypes},
		{"_rels/.rels", docxRootRels},
		{"word/document.xml", document},
		{"word/_rels/document.xml.rels", docxDocumentRels},
		{"word/styles.xml", docxStyles},
	})
	return packed, made, err
}

// runsXML writes spans as runs; bold makes every run bold.
func runsXML(spans []span, bold bool) string {
	var b strings.Builder
	for _, s := range spans {
		rpr := ""
		if s.bold || bold {
			rpr += "<w:b/>"
		}
		if s.italic {
			rpr += "<w:i/>"
		}
		if rpr != "" {
			rpr = "<w:rPr>" + rpr + "</w:rPr>"
		}
		lines := strings.Split(s.text, "\n")
		for i, line := range lines {
			if i > 0 {
				b.WriteString("<w:r>" + rpr + "<w:br/></w:r>")
			}
			if line != "" {
				b.WriteString("<w:r>" + rpr + "<w:t xml:space=\"preserve\">" + xmlText(line) + "</w:t></w:r>")
			}
		}
	}
	return b.String()
}

func tableXML(b block) string {
	cols := 0
	for _, r := range b.rows {
		cols = max(cols, len(r))
	}
	width := 9355 / max(cols, 1)
	var t strings.Builder
	t.WriteString("<w:tbl><w:tblPr><w:tblW w:w=\"0\" w:type=\"auto\"/><w:tblBorders>")
	for _, side := range []string{"top", "left", "bottom", "right", "insideH", "insideV"} {
		fmt.Fprintf(&t, "<w:%s w:val=\"single\" w:sz=\"4\" w:space=\"0\" w:color=\"auto\"/>", side)
	}
	t.WriteString("</w:tblBorders><w:tblLook w:val=\"04A0\"/></w:tblPr><w:tblGrid>")
	for range cols {
		fmt.Fprintf(&t, "<w:gridCol w:w=\"%d\"/>", width)
	}
	t.WriteString("</w:tblGrid>")
	for i, r := range b.rows {
		t.WriteString("<w:tr>")
		for j := range cols {
			fmt.Fprintf(&t, "<w:tc><w:tcPr><w:tcW w:w=\"%d\" w:type=\"dxa\"/></w:tcPr><w:p>", width)
			if j < len(r) {
				t.WriteString(runsXML(r[j], b.header && i == 0))
			}
			t.WriteString("</w:p></w:tc>")
		}
		t.WriteString("</w:tr>")
	}
	t.WriteString("</w:tbl>")
	return t.String()
}

// part is one part of a new package.
type part struct{ name, content string }

func pack(parts []part) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, p := range parts {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: p.name, Method: zip.Deflate, Modified: fixedTime})
		if err != nil {
			return nil, err
		}
		if _, err := w.Write([]byte(p.content)); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

const (
	xmlHeader = "<?xml version=\"1.0\" encoding=\"UTF-8\" standalone=\"yes\"?>\n"
	nsR       = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
	nsPkgRels = "http://schemas.openxmlformats.org/package/2006/relationships"
	relOffice = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument"
	relStyles = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles"

	docxContentTypes = xmlHeader + "<Types xmlns=\"http://schemas.openxmlformats.org/package/2006/content-types\">" +
		"<Default Extension=\"rels\" ContentType=\"application/vnd.openxmlformats-package.relationships+xml\"/>" +
		"<Default Extension=\"xml\" ContentType=\"application/xml\"/>" +
		"<Override PartName=\"/word/document.xml\" ContentType=\"application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml\"/>" +
		"<Override PartName=\"/word/styles.xml\" ContentType=\"application/vnd.openxmlformats-officedocument.wordprocessingml.styles+xml\"/>" +
		"</Types>"
	docxRootRels = xmlHeader + "<Relationships xmlns=\"" + nsPkgRels + "\">" +
		"<Relationship Id=\"rId1\" Type=\"" + relOffice + "\" Target=\"word/document.xml\"/></Relationships>"
	docxDocumentRels = xmlHeader + "<Relationships xmlns=\"" + nsPkgRels + "\">" +
		"<Relationship Id=\"rId1\" Type=\"" + relStyles + "\" Target=\"styles.xml\"/></Relationships>"
	docxStyles = xmlHeader + "<w:styles xmlns:w=\"" + nsW + "\">" +
		"<w:docDefaults><w:rPrDefault><w:rPr><w:rFonts w:ascii=\"Times New Roman\" w:hAnsi=\"Times New Roman\" w:cs=\"Times New Roman\" w:eastAsia=\"Times New Roman\"/>" +
		"<w:sz w:val=\"24\"/><w:szCs w:val=\"24\"/><w:lang w:val=\"ru-RU\"/></w:rPr></w:rPrDefault>" +
		"<w:pPrDefault><w:pPr><w:spacing w:after=\"120\" w:line=\"264\" w:lineRule=\"auto\"/></w:pPr></w:pPrDefault></w:docDefaults>" +
		"<w:style w:type=\"paragraph\" w:default=\"1\" w:styleId=\"Normal\"><w:name w:val=\"Normal\"/><w:qFormat/></w:style>" +
		"<w:style w:type=\"paragraph\" w:styleId=\"Heading1\"><w:name w:val=\"heading 1\"/><w:basedOn w:val=\"Normal\"/><w:next w:val=\"Normal\"/><w:qFormat/>" +
		"<w:pPr><w:keepNext/><w:spacing w:before=\"240\" w:after=\"120\"/><w:outlineLvl w:val=\"0\"/></w:pPr><w:rPr><w:b/><w:sz w:val=\"32\"/><w:szCs w:val=\"32\"/></w:rPr></w:style>" +
		"<w:style w:type=\"paragraph\" w:styleId=\"Heading2\"><w:name w:val=\"heading 2\"/><w:basedOn w:val=\"Normal\"/><w:next w:val=\"Normal\"/><w:qFormat/>" +
		"<w:pPr><w:keepNext/><w:spacing w:before=\"200\" w:after=\"100\"/><w:outlineLvl w:val=\"1\"/></w:pPr><w:rPr><w:b/><w:sz w:val=\"28\"/><w:szCs w:val=\"28\"/></w:rPr></w:style>" +
		"<w:style w:type=\"paragraph\" w:styleId=\"Heading3\"><w:name w:val=\"heading 3\"/><w:basedOn w:val=\"Normal\"/><w:next w:val=\"Normal\"/><w:qFormat/>" +
		"<w:pPr><w:keepNext/><w:spacing w:before=\"160\" w:after=\"80\"/><w:outlineLvl w:val=\"2\"/></w:pPr><w:rPr><w:b/><w:sz w:val=\"24\"/><w:szCs w:val=\"24\"/></w:rPr></w:style>" +
		"</w:styles>"
)
