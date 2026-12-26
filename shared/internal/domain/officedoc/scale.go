package officedoc

import (
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
)

// SkippedCell identifies a cell excluded from scaling and explains why.
type SkippedCell struct {
	// Ref is the cell address.
	Ref string
	// Reason is "formula", "date", or "not_number".
	Reason string
}

// ScaleCells multiplies numeric cells in r by the decimal factor by. If to is given,
// it rounds to a multiple of that positive decimal step, with ties away from zero.
// Otherwise it keeps the original decimal places, with at least two for a fractional result.
// A delimited table keeps its own decimal sign, so "1200,50" becomes "1320,55".
func ScaleCells(cells []Cell, r Range, by, to string) ([]CellWrite, []SkippedCell, error) {
	factor, ok := parseDecimal(by)
	if !ok {
		return nil, nil, fmt.Errorf("%w: invalid scale factor %q", ErrSource, by)
	}
	var step decimal
	if to != "" {
		step, ok = parseDecimal(to)
		if !ok || step.value.Sign() <= 0 {
			return nil, nil, fmt.Errorf("%w: invalid rounding step %q", ErrSource, to)
		}
	}
	var writes []CellWrite
	var skipped []SkippedCell
	comma := commaTable(cells)
	for _, c := range cells {
		if c.Row < r.Row1 || c.Row > r.Row2 || c.Col < r.Col1 || c.Col > r.Col2 {
			continue
		}
		n, why := scaleNumber(c)
		if why != "" {
			skipped = append(skipped, SkippedCell{Ref: CellRef(c.Row, c.Col), Reason: why})
			continue
		}
		if len(writes) >= MaxFileEdits {
			return nil, nil, ErrResultTooLarge
		}
		value := scaledValue(n, factor.value, step)
		if c.kind != "" && !plainNumber(value) {
			return nil, nil, fmt.Errorf("%w: %s cannot store %q as an Excel number", ErrSource, CellRef(c.Row, c.Col), value)
		}
		if _, own := c.number(); own || comma && !strings.Contains(c.Value, ".") {
			value = strings.Replace(value, ".", ",", 1)
		}
		writes = append(writes, CellWrite{Row: c.Row, Col: c.Col, Value: value})
	}
	return writes, skipped, nil
}

func scaleNumber(c Cell) (number decimal, reason string) {
	switch {
	case c.formulaOwned || c.Formula != "":
		return decimal{}, "formula"
	case c.Date:
		return decimal{}, "date"
	case !numericCell(c):
		return decimal{}, "not_number"
	}
	text, _ := c.number()
	n, ok := parseDecimal(text)
	if !ok {
		return decimal{}, "not_number"
	}
	if c.kind == "n" {
		power := n.integerDigits - 15
		if n.places > -power {
			rounded := roundStep(n.value, decimalPower(power))
			n.places = min(n.places, max(0, -power))
			if rounded.Cmp(n.value) != 0 {
				_, frac, _ := strings.Cut(rounded.FloatString(n.places), ".")
				n.places = len(strings.TrimRight(frac, "0"))
				n.value = rounded
			}
		}
	}
	return n, ""
}

func scaledValue(n decimal, factor *big.Rat, step decimal) string {
	value := new(big.Rat).Mul(n.value, factor)
	if step.value != nil {
		return decimalString(roundStep(value, step.value), step.places)
	}
	places := n.places
	if !value.IsInt() {
		places = max(places, 2)
	}
	return decimalString(value, places)
}

func decimalString(value *big.Rat, places int) string {
	s := value.FloatString(places)
	if strings.HasPrefix(s, "-") && strings.Trim(s[1:], "0.") == "" {
		return s[1:]
	}
	return s
}

func roundStep(value, step *big.Rat) *big.Rat {
	units := new(big.Rat).Quo(value, step)
	units.SetString(units.FloatString(0))
	return units.Mul(units, step)
}

func decimalPower(power int) *big.Rat {
	x := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(max(power, -power))), nil)
	if power < 0 {
		return new(big.Rat).SetFrac(big.NewInt(1), x)
	}
	return new(big.Rat).SetInt(x)
}

type decimal struct {
	value         *big.Rat
	places        int
	integerDigits int
}

// parseDecimal accepts bounded decimal and scientific notation without fractions or binary floats.
func parseDecimal(s string) (decimal, bool) {
	const maxDecimalSize = 1024
	if s == "" || len(s) > maxDecimalSize {
		return decimal{}, false
	}
	number := s
	if s[0] == '-' || s[0] == '+' {
		number = s[1:]
	}
	exponent := 0
	if i := strings.IndexAny(number, "eE"); i >= 0 {
		exp, err := strconv.Atoi(number[i+1:])
		if err != nil || exp < -maxDecimalSize || exp > maxDecimalSize {
			return decimal{}, false
		}
		exponent, number = exp, number[:i]
	}
	whole, frac, _ := strings.Cut(number, ".")
	digits := whole + frac
	if digits == "" || strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return decimal{}, false
	}
	value, ok := new(big.Rat).SetString(s)
	leading := len(digits) - len(strings.TrimLeft(digits, "0"))
	return decimal{value: value, places: max(0, len(frac)-exponent), integerDigits: len(whole) + exponent - leading}, ok
}

func numericCell(c Cell) bool {
	if c.kind != "" {
		return c.kind == "n" && c.Value != ""
	}
	// Delimited tables have no declared types. Leading zeros still identify text such as account numbers.
	text, _ := c.number()
	s := strings.TrimPrefix(strings.TrimPrefix(text, "-"), "+")
	if len(s) > 1 && s[0] == '0' && s[1] >= '0' && s[1] <= '9' {
		return false
	}
	_, ok := parseDecimal(text)
	return ok
}

// number returns the value with a decimal point and reports whether the cell writes a comma there. A spreadsheet saves prices so
// where the comma is the decimal sign; a table separated by commas cannot be told from one with thousands separators, so it is not read so.
func (c Cell) number() (string, bool) {
	if c.delimiter == 0 || c.delimiter == ',' || strings.Count(c.Value, ",") != 1 || strings.Contains(c.Value, ".") {
		return c.Value, false
	}
	return strings.Replace(c.Value, ",", ".", 1), true
}

// commaTable reports whether a new fraction in these cells takes a decimal comma: the first fraction among them shows the sign, and
// without one the semicolon does, which spreadsheets choose as the separator where the comma is taken by fractions.
func commaTable(cells []Cell) bool {
	semicolon := false
	for _, c := range cells {
		if _, comma := c.number(); comma && numericCell(c) {
			return true
		}
		if c.delimiter != 0 && strings.Contains(c.Value, ".") && numericCell(c) {
			return false
		}
		semicolon = semicolon || c.delimiter == ';'
	}
	return semicolon
}

// CellTypesError lists cells whose proposed values would replace a number or a date with text.
type CellTypesError struct {
	// Refs are the addresses that need a numeric value or an empty value to clear the cell.
	Refs []string
}

// Error lists the cells that require numbers.
func (e *CellTypesError) Error() string {
	return "officedoc: use numbers with a decimal point (Excel day numbers for dates) in " + strings.Join(e.Refs, ", ")
}

// CheckTypes refuses replacing the numbers or dates of a workbook with text. Clearing a cell is allowed. A delimited table declares no
// types, a phone and a price look alike there, so any value may replace another.
func CheckTypes(before []Cell, writes []CellWrite) error {
	if len(writes) > MaxFileEdits {
		return ErrResultTooLarge
	}
	byCell := make(map[[2]int]string, len(writes))
	for _, w := range writes {
		if !validFileCell(w.Row, w.Col) {
			return fmt.Errorf("%w: a cell outside the sheet", ErrSource)
		}
		byCell[[2]int{w.Row, w.Col}] = w.Value
	}
	var refs []string
	for _, c := range before {
		value := byCell[[2]int{c.Row, c.Col}]
		if value == "" || c.kind == "" || !c.Date && !numericCell(c) || plainNumber(value) {
			continue
		}
		refs = append(refs, CellRef(c.Row, c.Col))
	}
	if len(refs) > 0 {
		slices.Sort(refs)
		return &CellTypesError{Refs: refs}
	}
	return nil
}
