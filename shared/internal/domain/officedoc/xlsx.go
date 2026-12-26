package officedoc

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	nsS       = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"
	maxColumn = 16384
	maxRow    = 1048576
)

// Cell is one cell of a sheet that holds something.
type Cell struct {
	// Ref is the address of the cell, as "B7".
	Ref string
	// Row and Col are the place of the cell, from one.
	Row, Col int
	// Value is the value as the file records it: the text of a string, a number as written, the Russian words for TRUE or FALSE for a
	// logical value, the code of an error (#DIV/0!).
	Value string
	// Formula is the formula of the cell without "=", empty when it has none; a cell of a shared formula gets the text of
	// the formula it shares, which is written for the first cell of the range.
	Formula string
	// Date reports an ISO date or a number of days in a date or time format.
	Date bool

	kind         string
	formulaSpec  *cellFormula
	formulaOwned bool
	// delimiter separates the cells of a delimited table; it is zero for a workbook, whose cells declare their types.
	delimiter rune
}

// Sheet is one sheet of a workbook.
type Sheet struct {
	// Name is the name of the sheet.
	Name string
	// Ref is the range the cells of the sheet take, as "A1:F40", empty for an empty sheet.
	Ref string
	// Rows and Cols are the size of Ref.
	Rows, Cols int
	part       string
}

// Workbook is an opened Excel workbook: its sheets and, once read, their cells.
type Workbook struct {
	Sheets   []Sheet
	a        *archive
	shared   []string
	dates    []bool
	date1904 bool
	cells    map[string][]Cell
	counted  int
	text     int
}

// OpenXlsx opens a workbook: it reads the list of sheets, the shared strings and the formats of the cells, and the cells
// of every sheet, so each sheet knows the range its cells take.
func OpenXlsx(data []byte) (*Workbook, error) {
	a, err := openArchive(data)
	if err != nil {
		return nil, err
	}
	wb := &Workbook{a: a, cells: map[string][]Cell{}}
	raw, ok, err := a.read("xl/workbook.xml")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: no xl/workbook.xml", ErrNotDocument)
	}
	targets := map[string]string{}
	if rels, ok, err := a.read("xl/_rels/workbook.xml.rels"); err != nil {
		return nil, err
	} else if ok {
		targets = relTargets(rels, "xl")
	}
	if err := wb.readSheets(raw, targets); err != nil {
		return nil, err
	}
	if raw, ok, err := a.read("xl/sharedStrings.xml"); err != nil {
		return nil, err
	} else if ok {
		if wb.shared, err = sharedStrings(raw); err != nil {
			return nil, err
		}
	}
	if raw, ok, err := a.read("xl/styles.xml"); err != nil {
		return nil, err
	} else if ok {
		wb.dates = dateStyles(raw)
	}
	for i := range wb.Sheets {
		cells, err := wb.load(&wb.Sheets[i])
		if err != nil {
			return nil, err
		}
		wb.Sheets[i].Ref, wb.Sheets[i].Rows, wb.Sheets[i].Cols = extent(cells)
	}
	return wb, nil
}

// relTargets maps the ids of the relationships of a part to the names of their targets, resolved against dir.
func relTargets(raw []byte, dir string) map[string]string {
	out := map[string]string{}
	d := xml.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := d.Token()
		if err != nil {
			return out
		}
		if t, ok := tok.(xml.StartElement); ok && t.Name.Local == "Relationship" {
			target := attr(t, "Target")
			if rest, ok := strings.CutPrefix(target, "/"); ok {
				target = rest
			} else {
				target = path.Join(dir, target)
			}
			out[attr(t, "Id")] = target
		}
	}
}

func (wb *Workbook) readSheets(raw []byte, targets map[string]string) error {
	d := xml.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%w: xl/workbook.xml: %w", ErrNotDocument, err)
		}
		t, ok := tok.(xml.StartElement)
		if ok && t.Name.Local == "workbookPr" {
			epoch := attr(t, "date1904")
			wb.date1904 = epoch == "1" || epoch == "true"
		}
		if !ok || t.Name.Local != "sheet" {
			continue
		}
		var id string
		for _, at := range t.Attr {
			if at.Name.Local == "id" && at.Name.Space != "" {
				id = at.Value
			}
		}
		part := targets[id]
		if part == "" {
			part = "xl/worksheets/sheet" + attr(t, "sheetId") + ".xml"
		}
		wb.Sheets = append(wb.Sheets, Sheet{Name: attr(t, "name"), part: part})
	}
}

// sharedStrings reads the table of shared strings; the phonetic runs of a string are not part of it.
func sharedStrings(raw []byte) ([]string, error) {
	d := xml.NewDecoder(bytes.NewReader(raw))
	var (
		out  []string
		cur  strings.Builder
		inSI bool
		phon int
	)
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%w: xl/sharedStrings.xml: %w", ErrNotDocument, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				inSI = true
				cur.Reset()
			case "rPh":
				phon++
			case "t":
				if inSI && phon == 0 {
					var s string
					if err := d.DecodeElement(&s, &t); err != nil {
						return nil, fmt.Errorf("%w: xl/sharedStrings.xml: %w", ErrNotDocument, err)
					}
					cur.WriteString(s)
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "si":
				out = append(out, cur.String())
				inSI = false
				if len(out) > MaxCells {
					return nil, fmt.Errorf("%w: more than %d shared strings", ErrTooLarge, MaxCells)
				}
			case "rPh":
				phon--
			}
		}
	}
}

// dateStyles reports, for each cell format (cellXfs) of a workbook, whether its number format shows a date or a time.
func dateStyles(raw []byte) []bool {
	custom := map[int]string{}
	var out []bool
	d := xml.NewDecoder(bytes.NewReader(raw))
	inXfs := false
	for {
		tok, err := d.Token()
		if err != nil {
			return out
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "numFmt":
				if id, err := strconv.Atoi(attr(t, "numFmtId")); err == nil {
					custom[id] = attr(t, "formatCode")
				}
			case "cellXfs":
				inXfs = true
			case "xf":
				if inXfs {
					id, _ := strconv.Atoi(attr(t, "numFmtId"))
					out = append(out, dateFormat(id, custom[id]))
				}
			}
		case xml.EndElement:
			if t.Name.Local == "cellXfs" {
				inXfs = false
			}
		}
	}
}

var (
	quotedFormat  = regexp.MustCompile("\"[^\"]*\"|\\[[^\\]]*\\]|\\\\.")
	dateFormatRun = regexp.MustCompile("[dmyhsдмгчс]")
)

// dateFormat tells a date or time number format: a built-in one (14–22, 27–36, 45–47, 50–58) or a code with day, month,
// year, hour or second outside quotes and brackets.
func dateFormat(id int, code string) bool {
	switch {
	case id >= 14 && id <= 22, id >= 27 && id <= 36, id >= 45 && id <= 47, id >= 50 && id <= 58:
		return true
	case code == "":
		return false
	}
	code = strings.ToLower(quotedFormat.ReplaceAllString(code, ""))
	return dateFormatRun.MatchString(code) && !strings.Contains(code, "general")
}

// load reads the cells of a sheet once.
func (wb *Workbook) load(s *Sheet) ([]Cell, error) {
	if cells, ok := wb.cells[s.Name]; ok {
		return cells, nil
	}
	raw, ok, err := wb.a.read(s.part)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: the sheet %q has no part %s", ErrNotDocument, s.Name, s.part)
	}
	cells, err := wb.parseSheet(raw)
	if err != nil {
		return nil, fmt.Errorf("sheet %q: %w", s.Name, err)
	}
	wb.cells[s.Name] = cells
	return cells, nil
}

func (wb *Workbook) parseSheet(raw []byte) ([]Cell, error) {
	d := xml.NewDecoder(bytes.NewReader(raw))
	var (
		cells         []Cell
		row           int
		col           int
		cur           *Cell
		kind          string
		style         int
		value         strings.Builder
		inline        strings.Builder
		shared        = map[string]string{}
		formulaRanges []Range
		inIS          bool
	)
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			markFormulaRanges(cells, formulaRanges)
			return cells, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrNotDocument, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				if r, err := strconv.Atoi(attr(t, "r")); err == nil && r > 0 {
					row = r
				} else {
					row++
				}
				col = 0
			case "c":
				r, c, ok := ParseRef(attr(t, "r"))
				if !ok {
					r, c = max(row, 1), col+1
				}
				row, col = r, c
				cur = &Cell{Row: r, Col: c, Ref: CellRef(r, c)}
				kind = attr(t, "t")
				cur.kind = kind
				if cur.kind == "" {
					cur.kind = "n"
				}
				style, _ = strconv.Atoi(attr(t, "s"))
				value.Reset()
				inline.Reset()
			case "v":
				if cur != nil {
					var s string
					if err := d.DecodeElement(&s, &t); err != nil {
						return nil, fmt.Errorf("%w: %w", ErrNotDocument, err)
					}
					value.WriteString(s)
				}
			case "f":
				if cur != nil {
					var s string
					if err := d.DecodeElement(&s, &t); err != nil {
						return nil, fmt.Errorf("%w: %w", ErrNotDocument, err)
					}
					cur.formulaSpec = newCellFormula(s, t.Attr)
					cur.formulaOwned = true
					switch attr(t, "t") {
					case "array", "dataTable", "shared":
						if rng, ok := ParseRange(attr(t, "ref")); ok {
							formulaRanges = append(formulaRanges, rng)
						}
					}
					si := attr(t, "si")
					switch {
					case s != "":
						cur.Formula = s
						if attr(t, "t") == "shared" && si != "" {
							shared[si] = s
						}
					case si != "":
						cur.Formula = shared[si]
					}
				}
			case "is":
				inIS = true
			case "rPh":
				if inIS {
					if err := d.Skip(); err != nil {
						return nil, fmt.Errorf("%w: %w", ErrNotDocument, err)
					}
				}
			case "t":
				if cur != nil && inIS {
					var s string
					if err := d.DecodeElement(&s, &t); err != nil {
						return nil, fmt.Errorf("%w: %w", ErrNotDocument, err)
					}
					inline.WriteString(s)
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "is":
				inIS = false
			case "c":
				if cur == nil {
					continue
				}
				cur.Value = wb.cellValue(kind, value.String(), inline.String())
				cur.Date = kind == "d" || (kind == "" || kind == "n") && style >= 0 && style < len(wb.dates) && wb.dates[style]
				if cur.Value != "" || cur.formulaOwned {
					// The text is counted as it unfolds, before any output is built from it: a shared string or formula many
					// cells name counts once for each of them.
					if wb.text += len(cur.Value) + len(cur.Formula); wb.text > MaxCellTextBytes {
						return nil, fmt.Errorf("%w: the cells hold more than %d bytes of text", ErrTooLarge, MaxCellTextBytes)
					}
					cells = append(cells, *cur)
					wb.counted++
					if wb.counted > MaxCells {
						return nil, fmt.Errorf("%w: more than %d cells", ErrTooLarge, MaxCells)
					}
				}
				cur = nil
			}
		}
	}
}

func (wb *Workbook) cellValue(kind, v, inline string) string {
	switch kind {
	case "s":
		i, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || i < 0 || i >= len(wb.shared) {
			return v
		}
		return wb.shared[i]
	case "inlineStr":
		return inline
	case "b":
		switch strings.TrimSpace(v) {
		case "1":
			return "ИСТИНА"
		case "0":
			return "ЛОЖЬ"
		}
	}
	return v
}

// extent returns the range the cells take.
func extent(cells []Cell) (ref string, rows, cols int) {
	if len(cells) == 0 {
		return "", 0, 0
	}
	r1, c1, r2, c2 := cells[0].Row, cells[0].Col, cells[0].Row, cells[0].Col
	for _, c := range cells {
		r1, c1, r2, c2 = min(r1, c.Row), min(c1, c.Col), max(r2, c.Row), max(c2, c.Col)
	}
	return CellRef(r1, c1) + ":" + CellRef(r2, c2), r2 - r1 + 1, c2 - c1 + 1
}

// Sheet finds a sheet by its name: exactly, then ignoring case, spaces at the ends and the quotes «» or ' around it.
func (wb *Workbook) Sheet(name string) (Sheet, bool) {
	for _, s := range wb.Sheets {
		if s.Name == name {
			return s, true
		}
	}
	want := strings.ToLower(strings.TrimSpace(strings.Trim(strings.TrimSpace(name), "«»'\"")))
	for _, s := range wb.Sheets {
		if strings.ToLower(strings.TrimSpace(s.Name)) == want {
			return s, true
		}
	}
	return Sheet{}, false
}

// Range is a rectangle of cells, from one.
type Range struct{ Row1, Col1, Row2, Col2 int }

// String writes the range as "A1:F40".
func (r Range) String() string { return CellRef(r.Row1, r.Col1) + ":" + CellRef(r.Row2, r.Col2) }

// ParseRange reads a range "A1:F40" or one cell "B7"; the "$" of absolute addresses and the order of the corners do not
// matter.
func ParseRange(s string) (Range, bool) {
	s = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(s), "$", ""))
	a, b, found := strings.Cut(s, ":")
	if !found {
		b = a
	}
	r1, c1, ok1 := ParseRef(a)
	r2, c2, ok2 := ParseRef(b)
	if !ok1 || !ok2 {
		return Range{}, false
	}
	return Range{min(r1, r2), min(c1, c2), max(r1, r2), max(c1, c2)}, true
}

// ParseRef reads a cell address "B7" into its row and column.
func ParseRef(s string) (row, col int, ok bool) {
	s = strings.ToUpper(strings.TrimSpace(s))
	i := 0
	for i < len(s) && s[i] >= 'A' && s[i] <= 'Z' {
		col = col*26 + int(s[i]-'A'+1)
		i++
		if col > maxColumn {
			return 0, 0, false
		}
	}
	if i == 0 || i == len(s) {
		return 0, 0, false
	}
	row, err := strconv.Atoi(s[i:])
	if err != nil || row < 1 || row > maxRow || s[i] == '+' || s[i] == '-' {
		return 0, 0, false
	}
	return row, col, true
}

// CellRef writes the address of a cell, as "B7".
func CellRef(row, col int) string {
	return ColumnName(col) + strconv.Itoa(row)
}

// ColumnName writes the letters of a column, from one: 1 is A, 27 is AA.
func ColumnName(col int) string {
	var b []byte
	for col > 0 {
		col--
		b = append(b, byte('A'+col%26))
		col /= 26
	}
	slices.Reverse(b)
	return string(b)
}

// Cells returns the cells of the sheet inside the range, row by row.
func (wb *Workbook) Cells(sheet Sheet, r Range) ([]Cell, error) {
	cells, err := wb.load(&sheet)
	if err != nil {
		return nil, err
	}
	var out []Cell
	for _, c := range cells {
		if c.Row >= r.Row1 && c.Row <= r.Row2 && c.Col >= r.Col1 && c.Col <= r.Col2 {
			out = append(out, c)
		}
	}
	slices.SortStableFunc(out, func(a, b Cell) int {
		if a.Row != b.Row {
			return a.Row - b.Row
		}
		return a.Col - b.Col
	})
	return out, nil
}

// Hit is one cell a search found: its sheet, the cell and the whole row it stands in.
type Hit struct {
	Sheet string
	Cell  Cell
	Row   []Cell
}

// MaxHits bounds the cells one search returns.
const MaxHits = 500

// Find searches the values of the cells of every sheet for the needle, compared in the form of [Normalize]; a formula is
// not searched. It returns at most MaxHits cells and the number of all the cells found.
func (wb *Workbook) Find(needle string) (hits []Hit, total int, err error) {
	n := Normalize(needle)
	for _, s := range wb.Sheets {
		cells, err := wb.load(&s)
		if err != nil {
			return nil, 0, err
		}
		for _, c := range cells {
			if !contains(c.Value, n) {
				continue
			}
			total++
			if len(hits) >= MaxHits {
				continue
			}
			row, err := wb.Cells(s, Range{c.Row, 1, c.Row, maxColumn})
			if err != nil {
				return nil, 0, err
			}
			hits = append(hits, Hit{Sheet: s.Name, Cell: c, Row: row})
		}
	}
	return hits, total, nil
}
