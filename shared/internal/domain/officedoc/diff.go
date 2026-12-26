package officedoc

import (
	"bytes"
	"cmp"
	"encoding/xml"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"
)

// CellDiff is one value or formula change in a table.
type CellDiff struct {
	// Sheet is the worksheet name, or empty for a delimited table.
	Sheet string
	// Ref is the cell address.
	Ref string
	// Label is the first nonempty text cell to the left, or the first to the right if none is to the left.
	Label string
	// Before and After are the display values, with calendar dates and changed formulas formatted for reading.
	Before, After string
	// BeforeValue and AfterValue are the recorded values, including the unformatted day number of an Excel date.
	BeforeValue, AfterValue string
	// WasNumber reports that the old value was numeric, including an Excel date serial.
	WasNumber bool
	// FormulaChanged reports a change to the formula, even when both cached values are the same.
	FormulaChanged bool
}

// DiffTable compares all the worksheets of two XLSX workbooks or the cells of two delimited tables.
// The optional delimiter applies to both inputs. By default it is inferred from the original table.
func DiffTable(before, after []byte, delimiter ...rune) ([]CellDiff, error) {
	if len(delimiter) > 1 {
		return nil, fmt.Errorf("%w: expected one table delimiter", ErrSource)
	}
	if isZip(before) || isZip(after) {
		return diffWorkbooks(before, after)
	}
	delim := rune(0)
	if len(delimiter) == 1 {
		delim = delimiter[0]
	}
	old, err := ReadTable(before, delim)
	if err != nil {
		return nil, err
	}
	now, err := ReadTable(after, old.Delimiter)
	if err != nil {
		return nil, err
	}
	return diffCells(nil, "", old.cells, now.cells, false, false), nil
}

func isZip(data []byte) bool {
	return bytes.HasPrefix(data, []byte("PK\x03\x04")) || bytes.HasPrefix(data, []byte("PK\x05\x06"))
}

// Signed reports whether an OOXML archive contains a digital signature part.
func Signed(data []byte) bool {
	a, err := openArchive(data)
	if err != nil {
		return false
	}
	for name := range a.folded {
		if rest, ok := strings.CutPrefix(name, "_xmlsignatures/"); ok && rest != "" {
			return true
		}
	}
	return false
}

func diffWorkbooks(before, after []byte) ([]CellDiff, error) {
	old, err := OpenXlsx(before)
	if err != nil {
		return nil, err
	}
	now, err := OpenXlsx(after)
	if err != nil {
		return nil, err
	}
	var out []CellDiff
	for _, sheet := range old.Sheets {
		out = diffCells(out, sheet.Name, old.cells[sheet.Name], now.cells[sheet.Name], old.date1904, now.date1904)
	}
	for _, sheet := range now.Sheets {
		if _, ok := old.cells[sheet.Name]; !ok {
			out = diffCells(out, sheet.Name, nil, now.cells[sheet.Name], old.date1904, now.date1904)
		}
	}
	return out, nil
}

func cellOrder(a, b Cell) int {
	if a.Row != b.Row {
		return a.Row - b.Row
	}
	return a.Col - b.Col
}

func orderedCells(cells []Cell) []Cell {
	if !slices.IsSortedFunc(cells, cellOrder) {
		cells = slices.Clone(cells)
		slices.SortStableFunc(cells, cellOrder)
	}
	return cells
}

func diffCells(out []CellDiff, sheet string, old, now []Cell, old1904, now1904 bool) []CellDiff {
	old, now = orderedCells(old), orderedCells(now)
	for len(old) != 0 || len(now) != 0 {
		row := firstRow(old, now)
		var a, b []Cell
		a, old = takeRow(old, row)
		b, now = takeRow(now, row)
		oldLabels, newLabels := labelsInRow(a), labelsInRow(b)
		for len(a) != 0 || len(b) != 0 {
			x, y, restA, restB := takePair(a, b)
			a, b = restA, restB
			formula := !sameFormula(x, y)
			epoch := x.Date && y.Date && x.kind == "n" && y.kind == "n" && old1904 != now1904
			if x.Value == y.Value && valueKind(x) == valueKind(y) && !formula && !epoch {
				continue
			}
			col := max(x.Col, y.Col)
			label := oldLabels.forColumn(col)
			if label == "" {
				label = newLabels.forColumn(col)
			}
			out = append(out, CellDiff{
				Sheet: sheet, Ref: CellRef(row, col), Label: label,
				Before: displayCell(x, old1904, formula), After: displayCell(y, now1904, formula),
				BeforeValue: x.Value, AfterValue: y.Value, WasNumber: numericCell(x), FormulaChanged: formula,
			})
		}
	}
	return out
}

func valueKind(c Cell) string {
	switch c.kind {
	case "s", "inlineStr", "str":
		return "text"
	case "n", "d", "b", "e":
		if c.Value != "" {
			return c.kind
		}
		return ""
	default:
		return c.kind
	}
}

func firstRow(a, b []Cell) int {
	switch {
	case len(a) == 0:
		return b[0].Row
	case len(b) == 0:
		return a[0].Row
	default:
		return min(a[0].Row, b[0].Row)
	}
}

func takeRow(cells []Cell, row int) (line, rest []Cell) {
	end := 0
	for end < len(cells) && cells[end].Row == row {
		end++
	}
	return cells[:end], cells[end:]
}

func takePair(a, b []Cell) (left, right Cell, restA, restB []Cell) {
	switch {
	case len(a) == 0 || len(b) != 0 && b[0].Col < a[0].Col:
		return Cell{}, b[0], a, b[1:]
	case len(b) == 0 || a[0].Col < b[0].Col:
		return a[0], Cell{}, a[1:], b
	default:
		return a[0], b[0], a[1:], b[1:]
	}
}

type rowLabels struct{ first, second Cell }

func labelsInRow(row []Cell) rowLabels {
	var labels rowLabels
	for _, c := range row {
		if strings.TrimSpace(c.Value) == "" || c.Date || c.formulaOwned || c.Formula != "" {
			continue
		}
		if c.kind == "" && numericCell(c) || c.kind != "" && valueKind(c) != "text" {
			continue
		}
		if labels.first.Col == 0 {
			labels.first = c
		} else {
			labels.second = c
			break
		}
	}
	return labels
}

func (l rowLabels) forColumn(col int) string {
	if l.first.Col == col {
		return l.second.Value
	}
	return l.first.Value
}

func displayCell(c Cell, date1904, formulaChanged bool) string {
	if formulaChanged && c.formulaSpec != nil {
		return "=" + c.Formula
	}
	if c.Date && c.Value != "" {
		if c.kind == "d" {
			day, clock, _ := strings.Cut(c.Value, "T")
			if t, err := time.Parse("2006-01-02", day); err == nil {
				return joinClock(t.Format("02.01.2006"), clock[:min(len(clock), len("15:04"))])
			}
		} else if t := displaySerialDate(c.Value, date1904); t != "" {
			return t
		}
	}
	return c.Value
}

// joinClock adds the time of day to a date unless it is midnight, which is how a cell without a time counts.
func joinClock(date, clock string) string {
	if clock == "" || clock == "00:00" {
		return date
	}
	return date + " " + clock
}

func displaySerialDate(value string, date1904 bool) string {
	n, ok := parseDecimal(value)
	if !ok || n.value.Sign() < 0 || n.value.Cmp(big.NewRat(2958466, 1)) >= 0 {
		return ""
	}
	const dayMinutes = 24 * 60
	minutes, ok := new(big.Int).SetString(new(big.Rat).Mul(n.value, big.NewRat(dayMinutes, 1)).FloatString(0), 10)
	if !ok {
		return ""
	}
	days, minute := int(minutes.Int64()/dayMinutes), int(minutes.Int64()%dayMinutes)
	clock := fmt.Sprintf("%02d:%02d", minute/60, minute%60)
	if days == 0 && minute != 0 {
		return clock
	}
	return joinClock(serialDay(days, date1904), clock)
}

func serialDay(days int, date1904 bool) string {
	year := 1899
	switch {
	case date1904:
		year = 1903
		days++
	case days == 60:
		// Excel retains Lotus 1-2-3's fictitious leap day for 1900.
		return "29.02.1900"
	case days > 60:
		days--
	}
	return time.Date(year, time.December, 31, 0, 0, 0, 0, time.UTC).AddDate(0, 0, days).Format("02.01.2006")
}

type cellFormula struct {
	text  string
	attrs []xml.Attr
}

func newCellFormula(text string, attrs []xml.Attr) *cellFormula {
	slices.SortFunc(attrs, func(a, b xml.Attr) int {
		if n := cmp.Compare(a.Name.Space, b.Name.Space); n != 0 {
			return n
		}
		return cmp.Compare(a.Name.Local, b.Name.Local)
	})
	return &cellFormula{text: text, attrs: attrs}
}

func sameFormula(a, b Cell) bool {
	x, y := a.formulaSpec, b.formulaSpec
	if x == nil || y == nil {
		return x == y && a.Formula == b.Formula
	}
	return x.text == y.text && a.Formula == b.Formula && slices.Equal(x.attrs, y.attrs)
}

type coverageEvent struct {
	row, firstCol, lastCol, delta int
}

// markFormulaRanges marks cached cells owned by a shared formula, array formula or data table.
// A row sweep updates column intervals in a Fenwick tree without expanding the formula ranges.
func markFormulaRanges(cells []Cell, ranges []Range) {
	if len(ranges) == 0 || len(cells) == 0 {
		return
	}
	events := make([]coverageEvent, 0, len(ranges)*2)
	for _, r := range ranges {
		events = append(events, coverageEvent{r.Row1, r.Col1, r.Col2, 1}, coverageEvent{r.Row2 + 1, r.Col1, r.Col2, -1})
	}
	slices.SortFunc(events, func(a, b coverageEvent) int { return a.row - b.row })
	if slices.IsSortedFunc(cells, cellOrder) {
		applyCoverage(cells, events)
		return
	}
	// Sheets normally store their cells in coordinate order. Preserve the parser's order for unusual input.
	ordered := orderedCells(cells)
	applyCoverage(ordered, events)
	covered := make(map[[2]int]bool)
	for _, c := range ordered {
		if c.formulaOwned {
			covered[[2]int{c.Row, c.Col}] = true
		}
	}
	for i, c := range cells {
		cells[i].formulaOwned = covered[[2]int{c.Row, c.Col}]
	}
}

func applyCoverage(cells []Cell, events []coverageEvent) {
	var columns [maxColumn + 1]int
	add := func(col, delta int) {
		for ; col < len(columns); col += col & -col {
			columns[col] += delta
		}
	}
	for i, c := range cells {
		for len(events) > 0 && events[0].row <= c.Row {
			e := events[0]
			add(e.firstCol, e.delta)
			add(e.lastCol+1, -e.delta)
			events = events[1:]
		}
		coverage := 0
		for col := min(c.Col, maxColumn); col > 0; col -= col & -col {
			coverage += columns[col]
		}
		cells[i].formulaOwned = c.formulaOwned || coverage > 0
	}
}
