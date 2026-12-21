package officedoc

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MaxCellChars bounds the text of one cell, as Excel bounds it.
const MaxCellChars = 32767

// CellWrite is one value to write into a cell of a sheet. A value that is a plain number (the rule of XlsxFromCSV) is written
// as a number, every other value as text — leading zeros and long numbers among them, and a value that begins with "=", which
// is never a formula; an empty value clears the cell and keeps its format.
type CellWrite struct {
	Row, Col int
	Value    string
}

// SetReport tells what SetXlsx wrote.
type SetReport struct {
	// Sheet is the name of the sheet written.
	Sheet string
	// Ref is the range the written cells take, as "B2:D9".
	Ref string
	// Numbers, Texts and Cleared count the cells written as numbers, as text, and cleared.
	Numbers, Texts, Cleared int
}

// ErrNoSheet is returned for a sheet the workbook does not have.
var ErrNoSheet = errors.New("officedoc: the workbook has no such sheet")

// ProtectedCellsError refuses writes into cells a value must not be written to: nothing is written.
type ProtectedCellsError struct {
	// Formulas are the addresses of the cells a formula owns — a cell with a formula element of any kind (a data table and a cell of
	// a shared formula among them, whose element carries no text) or a cell inside the range of an array, data table or shared
	// formula — in the order of the sheet.
	Formulas []string
	// Merged are the hidden cells of merged ranges, in the order of the sheet: only the top left cell of a merged range shows its value.
	Merged []MergedCell
}

// MergedCell is a hidden cell of a merged range.
type MergedCell struct {
	// Ref is the address of the cell; Range is the merged range, whose first cell is the one to write.
	Ref   string
	Range Range
}

func (e *ProtectedCellsError) Error() string {
	refs := slices.Clone(e.Formulas)
	for _, m := range e.Merged {
		refs = append(refs, m.Ref+" ("+m.Range.String()+")")
	}
	return "officedoc: the cells cannot be written: " + strings.Join(refs, ", ")
}

// SetXlsx makes a new workbook from an existing one with values written into cells of one sheet. The written cells keep their
// format (the style of the cell); the other cells of the sheet, the other sheets, the styles, the shared strings, the formulas
// and every other part of the package stay as they were. A text is written in the cell itself (an inline string). The workbook
// is marked to be calculated again when it is opened, so the formulas that read the written cells show new values in Excel;
// the values the file records for them stay the old ones until then.
//
// A cell a formula owns and a hidden cell of a merged range are not written: such writes are refused all together with a
// [*ProtectedCellsError]. A workbook with
// macros is refused with [ErrMacros], one with a part whose name is unsafe as a path with [ErrUnsafePart], a sheet it does not
// have with [ErrNoSheet], a value longer than MaxCellChars characters with [ErrSource].
func SetXlsx(data []byte, sheetName string, writes []CellWrite) ([]byte, SetReport, error) {
	if len(writes) == 0 {
		return nil, SetReport{}, fmt.Errorf("%w: no value to write", ErrSource)
	}
	if len(writes) > MaxCells {
		return nil, SetReport{}, fmt.Errorf("%w: more than %d values", ErrResultTooLarge, MaxCells)
	}
	wb, err := OpenXlsx(data)
	if err != nil {
		return nil, SetReport{}, err
	}
	sheet, ok := wb.Sheet(sheetName)
	if !ok {
		return nil, SetReport{}, fmt.Errorf("%w: %q", ErrNoSheet, sheetName)
	}
	a, err := openArchive(data)
	if err != nil {
		return nil, SetReport{}, err
	}
	if err := checkFillable(a); err != nil {
		return nil, SetReport{}, err
	}
	// The last value given for a cell is the one written.
	byCell := map[[2]int]string{}
	var order [][2]int
	for _, w := range writes {
		if w.Row < 1 || w.Row > maxRow || w.Col < 1 || w.Col > maxColumn {
			return nil, SetReport{}, fmt.Errorf("%w: a cell outside the sheet", ErrSource)
		}
		if utf8.RuneCountInString(w.Value) > MaxCellChars {
			return nil, SetReport{}, fmt.Errorf("%w: the value of %s is longer than %d characters", ErrSource, CellRef(w.Row, w.Col), MaxCellChars)
		}
		key := [2]int{w.Row, w.Col}
		if _, seen := byCell[key]; !seen {
			order = append(order, key)
		}
		byCell[key] = w.Value
	}
	slices.SortFunc(order, func(x, y [2]int) int {
		if x[0] != y[0] {
			return x[0] - y[0]
		}
		return x[1] - y[1]
	})
	raw, ok, err := a.read(sheet.part)
	if err != nil {
		return nil, SetReport{}, err
	}
	if !ok {
		return nil, SetReport{}, fmt.Errorf("%w: the sheet %q has no part %s", ErrNotDocument, sheet.Name, sheet.part)
	}
	scan, err := scanSheet(raw)
	if err != nil {
		return nil, SetReport{}, fmt.Errorf("sheet %q: %w", sheet.Name, err)
	}
	if refused := scan.protected(order); refused != nil {
		return nil, SetReport{}, refused
	}
	report := SetReport{Sheet: sheet.Name}
	newSheet, err := scan.write(raw, order, byCell, &report)
	if err != nil {
		return nil, SetReport{}, err
	}
	changed := map[string][]byte{sheet.part: newSheet}
	if book, ok, err := a.read("xl/workbook.xml"); err != nil {
		return nil, SetReport{}, err
	} else if ok {
		if marked, err := calcOnLoad(book); err == nil {
			changed["xl/workbook.xml"] = marked
		}
	}
	packed, err := repack(a, changed)
	if err != nil {
		return nil, SetReport{}, err
	}
	return packed, report, nil
}

// sheetScan is where the parts of a sheet that a write touches stand in its XML.
type sheetScan struct {
	prefix    string   // the prefix of the names of the elements of the sheet, "" or as "x:"
	data      byteSpan // the start tag of sheetData
	dataSelf  bool     // sheetData is an empty element written as <sheetData/>
	dataClose int      // where the end tag of sheetData begins
	dim       byteSpan // the dimension element, zero when there is none
	dimRef    string
	rows      []rowScan
	formulas  []Range // the ranges of the array, data table and shared formulas
	merges    []Range // the merged ranges
}

// protected returns the refusal of the writes into cells a formula owns or hidden cells of merged ranges, nil when there is none.
func (s *sheetScan) protected(order [][2]int) *ProtectedCellsError {
	withFormula := map[[2]int]bool{}
	for _, r := range s.rows {
		for _, c := range r.cells {
			if c.formula {
				withFormula[[2]int{r.num, c.col}] = true
			}
		}
	}
	inside := func(rng Range, key [2]int) bool {
		return key[0] >= rng.Row1 && key[0] <= rng.Row2 && key[1] >= rng.Col1 && key[1] <= rng.Col2
	}
	var e ProtectedCellsError
	for _, key := range order {
		owned := withFormula[key]
		for _, rng := range s.formulas {
			owned = owned || inside(rng, key)
		}
		if owned {
			e.Formulas = append(e.Formulas, CellRef(key[0], key[1]))
			continue
		}
		for _, rng := range s.merges {
			if inside(rng, key) && (key[0] != rng.Row1 || key[1] != rng.Col1) {
				e.Merged = append(e.Merged, MergedCell{Ref: CellRef(key[0], key[1]), Range: rng})
				break
			}
		}
	}
	if len(e.Formulas) == 0 && len(e.Merged) == 0 {
		return nil
	}
	return &e
}

type rowScan struct {
	num     int
	tag     byteSpan // the start tag
	self    bool     // written as <row …/>
	closeAt int      // where its end tag begins
	cells   []cellScan
}

type cellScan struct {
	col     int
	span    byteSpan
	style   string
	formula bool // the cell has a formula element, with text or without
}

// scanSheet finds the sheet data, its rows and cells and the dimension of a sheet. A row or a cell without its address takes the
// next one, as the reader of the cells counts them.
func scanSheet(raw []byte) (*sheetScan, error) {
	d := xml.NewDecoder(bytes.NewReader(raw))
	s := &sheetScan{dataClose: -1}
	var (
		depth  int
		inData bool
		row    *rowScan
		cell   *cellScan
		dimAt  = -1
	)
	for {
		before := int(d.InputOffset())
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrNotDocument, err)
		}
		after := int(d.InputOffset())
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			self := bytes.HasSuffix(bytes.TrimRight(raw[before:after], " \t\r\n"), []byte("/>"))
			switch {
			case depth == 2 && t.Name.Local == "dimension" && t.Name.Space == nsS:
				dimAt, s.dimRef = before, attr(t, "ref")
			case depth == 2 && t.Name.Local == "sheetData" && t.Name.Space == nsS:
				inData, s.data, s.dataSelf = true, byteSpan{before, after}, self
				if q := tagName(raw[before:after]); strings.Contains(q, ":") {
					s.prefix = q[:strings.IndexByte(q, ':')+1]
				}
			case inData && depth == 3 && t.Name.Local == "row":
				num := 1
				if len(s.rows) > 0 {
					num = s.rows[len(s.rows)-1].num + 1
				}
				if r, err := strconv.Atoi(attr(t, "r")); err == nil && r > 0 {
					num = r
				}
				s.rows = append(s.rows, rowScan{num: num, tag: byteSpan{before, after}, self: self, closeAt: -1})
				row = &s.rows[len(s.rows)-1]
			case row != nil && depth == 4 && t.Name.Local == "c":
				col := 1
				if n := len(row.cells); n > 0 {
					col = row.cells[n-1].col + 1
				}
				if _, c, ok := ParseRef(attr(t, "r")); ok {
					col = c
				}
				row.cells = append(row.cells, cellScan{col: col, span: byteSpan{start: before}, style: attr(t, "s")})
				cell = &row.cells[len(row.cells)-1]
			case cell != nil && depth == 5 && t.Name.Local == "f":
				cell.formula = true
				switch attr(t, "t") {
				case "array", "dataTable", "shared":
					if rng, ok := ParseRange(attr(t, "ref")); ok {
						s.formulas = append(s.formulas, rng)
					}
				}
			case depth == 3 && t.Name.Local == "mergeCell" && t.Name.Space == nsS:
				if rng, ok := ParseRange(attr(t, "ref")); ok {
					s.merges = append(s.merges, rng)
				}
			}
		case xml.EndElement:
			switch {
			case depth == 2 && dimAt >= 0 && t.Name.Local == "dimension":
				s.dim, dimAt = byteSpan{dimAt, after}, -1
			case depth == 2 && inData && t.Name.Local == "sheetData":
				s.dataClose, inData = before, false
			case depth == 3 && row != nil:
				row.closeAt, row = before, nil
			case depth == 4 && cell != nil:
				cell.span.end, cell = after, nil
			}
			depth--
		}
	}
	if s.data.end == 0 || s.dataClose < 0 {
		return nil, fmt.Errorf("%w: the sheet has no sheetData", ErrNotDocument)
	}
	return s, nil
}

// sheetEdit is a change of the XML of a sheet: the bytes of span give way to text; an empty span inserts it. order keeps the
// insertions at one place in the order of their cells.
type sheetEdit struct {
	span  byteSpan
	order int
	text  string
}

// write returns the XML of the sheet with the values written.
func (s *sheetScan) write(raw []byte, order [][2]int, values map[[2]int]string, report *SetReport) ([]byte, error) {
	var edits []sheetEdit
	cost := 0
	r1, c1, r2, c2 := order[0][0], order[0][1], order[0][0], order[0][1]
	for k := 0; k < len(order); {
		rowNum := order[k][0]
		end := k
		for end < len(order) && order[end][0] == rowNum {
			end++
		}
		in := order[k:end]
		k = end
		ri := slices.IndexFunc(s.rows, func(r rowScan) bool { return r.num == rowNum })
		if ri < 0 {
			var b strings.Builder
			fmt.Fprintf(&b, "<%srow r=\"%d\">", s.prefix, rowNum)
			for _, key := range in {
				b.WriteString(s.cellXML(key, values[key], "", report))
			}
			b.WriteString("</" + s.prefix + "row>")
			at := s.dataClose
			if next := slices.IndexFunc(s.rows, func(r rowScan) bool { return r.num > rowNum }); next >= 0 {
				at = s.rows[next].tag.start
			}
			cost += b.Len()
			edits = append(edits, sheetEdit{span: byteSpan{at, at}, order: rowNum, text: b.String()})
		} else {
			row := s.rows[ri]
			if row.self {
				var b strings.Builder
				tag := strings.TrimSpace(string(raw[row.tag.start:row.tag.end]))
				b.WriteString(strings.TrimSpace(strings.TrimSuffix(tag, "/>")) + ">")
				for _, key := range in {
					b.WriteString(s.cellXML(key, values[key], "", report))
				}
				b.WriteString("</" + s.prefix + "row>")
				cost += b.Len()
				edits = append(edits, sheetEdit{span: row.tag, order: rowNum, text: b.String()})
			} else {
				for _, key := range in {
					ci := slices.IndexFunc(row.cells, func(c cellScan) bool { return c.col == key[1] })
					if ci >= 0 {
						text := s.cellXML(key, values[key], row.cells[ci].style, report)
						cost += len(text)
						edits = append(edits, sheetEdit{span: row.cells[ci].span, order: key[1], text: text})
						continue
					}
					at := row.closeAt
					if next := slices.IndexFunc(row.cells, func(c cellScan) bool { return c.col > key[1] }); next >= 0 {
						at = row.cells[next].span.start
					}
					text := s.cellXML(key, values[key], "", report)
					cost += len(text)
					edits = append(edits, sheetEdit{span: byteSpan{at, at}, order: key[1], text: text})
				}
			}
		}
		for _, key := range in {
			r1, c1, r2, c2 = min(r1, key[0]), min(c1, key[1]), max(r2, key[0]), max(c2, key[1])
		}
		if cost > MaxMadeBytes {
			return nil, fmt.Errorf("%w: the values would take more than %d bytes", ErrResultTooLarge, MaxMadeBytes)
		}
	}
	report.Ref = Range{r1, c1, r2, c2}.String()
	if s.dataSelf {
		// <sheetData/> becomes an element with the new rows: they all stand where its end tag would be.
		var b strings.Builder
		b.WriteString("<" + s.prefix + "sheetData>")
		for _, e := range edits {
			b.WriteString(e.text)
		}
		b.WriteString("</" + s.prefix + "sheetData>")
		edits = []sheetEdit{{span: s.data, text: b.String()}}
	}
	if s.dim.end > 0 {
		ref := report.Ref
		if old, ok := ParseRange(s.dimRef); ok {
			ref = Range{min(old.Row1, r1), min(old.Col1, c1), max(old.Row2, r2), max(old.Col2, c2)}.String()
		}
		edits = append(edits, sheetEdit{span: s.dim, text: "<" + s.prefix + "dimension ref=\"" + ref + "\"/>"})
	}
	slices.SortStableFunc(edits, func(x, y sheetEdit) int {
		if x.span.start != y.span.start {
			return x.span.start - y.span.start
		}
		return x.order - y.order
	})
	var out bytes.Buffer
	out.Grow(len(raw) + cost)
	pos := 0
	for _, e := range edits {
		if e.span.start < pos {
			return nil, fmt.Errorf("%w: the cells of the sheet overlap", ErrNotDocument)
		}
		out.Write(raw[pos:e.span.start])
		out.WriteString(e.text)
		pos = e.span.end
	}
	out.Write(raw[pos:])
	return out.Bytes(), nil
}

// cellXML writes one cell with its value, keeping its style, and counts it into the report.
func (s *sheetScan) cellXML(key [2]int, value, style string, report *SetReport) string {
	head := "<" + s.prefix + "c r=\"" + CellRef(key[0], key[1]) + "\""
	if style != "" {
		head += " s=\"" + xmlText(style) + "\""
	}
	switch {
	case value == "":
		report.Cleared++
		return head + "/>"
	case plainNumber(value):
		report.Numbers++
		return head + "><" + s.prefix + "v>" + value + "</" + s.prefix + "v></" + s.prefix + "c>"
	}
	report.Texts++
	return head + " t=\"inlineStr\"><" + s.prefix + "is><" + s.prefix + "t xml:space=\"preserve\">" + xmlText(value) +
		"</" + s.prefix + "t></" + s.prefix + "is></" + s.prefix + "c>"
}

var fullCalcAttr = regexp.MustCompile(`\s+fullCalcOnLoad\s*=\s*("[^"]*"|'[^']*')`)

// calcBefore reports an element of a workbook that stands after calcPr: a new calcPr goes before the first of them.
func calcBefore(local string) bool {
	switch local {
	case "oleSize", "customWorkbookViews", "pivotCaches", "smartTagPr", "smartTagTypes", "webPublishing", "fileRecoveryPr", "webPublishObjects", "extLst":
		return true
	}
	return false
}

// calcOnLoad marks a workbook to be calculated in full when it is opened: fullCalcOnLoad on its calcPr, which is added when the
// workbook has none.
func calcOnLoad(raw []byte) ([]byte, error) {
	d := xml.NewDecoder(bytes.NewReader(raw))
	depth := 0
	prefix := ""
	for {
		before := int(d.InputOffset())
		tok, err := d.Token()
		if err != nil {
			return nil, fmt.Errorf("%w: xl/workbook.xml: %w", ErrNotDocument, err)
		}
		after := int(d.InputOffset())
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth == 1 {
				if q := tagName(raw[before:after]); strings.Contains(q, ":") {
					prefix = q[:strings.IndexByte(q, ':')+1]
				}
				continue
			}
			if depth != 2 || t.Name.Space != nsS {
				continue
			}
			if t.Name.Local == "calcPr" {
				tag := fullCalcAttr.ReplaceAllString(string(raw[before:after]), "")
				closing := ">"
				if trimmed := strings.TrimRight(tag, " \t\r\n"); strings.HasSuffix(trimmed, "/>") {
					tag, closing = strings.TrimSuffix(trimmed, "/>"), "/>"
				} else {
					tag = strings.TrimSuffix(trimmed, ">")
				}
				return slices.Concat(raw[:before], []byte(strings.TrimRight(tag, " \t\r\n")+" fullCalcOnLoad=\"1\""+closing), raw[after:]), nil
			}
			if calcBefore(t.Name.Local) {
				return slices.Concat(raw[:before], []byte("<"+prefix+"calcPr fullCalcOnLoad=\"1\"/>"), raw[before:]), nil
			}
		case xml.EndElement:
			if depth == 1 {
				return slices.Concat(raw[:before], []byte("<"+prefix+"calcPr fullCalcOnLoad=\"1\"/>"), raw[before:]), nil
			}
			depth--
		}
	}
}
