package officedoc

import (
	"bytes"
	"encoding/binary"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
)

// MaxFileEdits bounds the number of changes in a file edit request.
const MaxFileEdits = 1000

// TextEdit replaces either one numbered line or every exact occurrence of Find in the original text.
type TextEdit struct {
	// Line is the one-based line number, or zero for an exact match.
	Line int
	// Find is the nonempty text to match when Line is zero.
	Find string
	// Text is the replacement, which keeps the line endings of the replaced text.
	Text string
}

type textPatch struct {
	byteSpan
	text string
}

type editableText struct {
	text, encoding string
	bom            []byte
	order          binary.AppendByteOrder
}

func openEditableText(data []byte) (editableText, error) {
	s, enc, err := DecodeText(data)
	if err != nil {
		return editableText{}, err
	}
	f := editableText{text: s, encoding: enc}
	switch enc {
	case EncodingUTF8BOM:
		f.bom = data[:3]
	case EncodingUTF16:
		big, _ := looksUTF16(data)
		if bytes.HasPrefix(data, []byte{0xff, 0xfe}) || bytes.HasPrefix(data, []byte{0xfe, 0xff}) {
			f.bom, big = data[:2], data[0] == 0xfe
		}
		f.order = binary.LittleEndian
		if big {
			f.order = binary.BigEndian
		}
		if len(data)%2 != 0 {
			return editableText{}, fmt.Errorf("%w: incomplete UTF-16 code unit", ErrNotDocument)
		}
	}
	// DecodeText replaces malformed input. An edit must never persist that substitution.
	if strings.ContainsRune(s, utf8.RuneError) {
		original, err := f.encode(nil)
		if err != nil || !bytes.Equal(original, data) {
			return editableText{}, fmt.Errorf("%w: text cannot be decoded losslessly", ErrNotDocument)
		}
	}
	return f, nil
}

func (f editableText) encode(patches []textPatch) ([]byte, error) {
	out := slices.Clone(f.bom)
	start := 0
	for _, p := range patches {
		var err error
		out, err = f.appendEncoded(out, f.text[start:p.start])
		if err != nil {
			return nil, err
		}
		out, err = f.appendEncoded(out, p.text)
		if err != nil {
			return nil, err
		}
		start = p.end
	}
	return f.appendEncoded(out, f.text[start:])
}

func (f editableText) edited(patches []textPatch) (data []byte, problem string, editErr error) {
	out, err := f.encode(patches)
	if err != nil {
		return nil, "", err
	}
	decoded, _, err := DecodeText(out)
	if err != nil {
		return nil, "", err
	}
	rest, offset := decoded, 0
	for _, p := range patches {
		var ok bool
		if rest, ok = strings.CutPrefix(rest, f.text[offset:p.start]); !ok {
			return nil, "", fmt.Errorf("%w: the edited text cannot be decoded in its original encoding", ErrSource)
		}
		if rest, ok = strings.CutPrefix(rest, p.text); !ok {
			return nil, "", fmt.Errorf("%w: the edited text cannot be decoded in its original encoding", ErrSource)
		}
		offset = p.end
	}
	if rest != f.text[offset:] {
		return nil, "", fmt.Errorf("%w: the edited text cannot be decoded in its original encoding", ErrSource)
	}
	return out, decoded, nil
}

func (f editableText) appendEncoded(out []byte, s string) ([]byte, error) {
	if f.order == nil && f.encoding != EncodingWin1251 {
		if len(s) > MaxFileBytes-len(out) {
			return nil, ErrResultTooLarge
		}
		return append(out, s...), nil
	}
	for _, r := range s {
		switch {
		case f.order != nil:
			if r <= 0xffff {
				out = f.order.AppendUint16(out, uint16(r)) //nolint:gosec // The rune fits in a UTF-16 code unit.
			} else {
				hi, lo := utf16.EncodeRune(r)
				out = f.order.AppendUint16(out, uint16(hi)) //nolint:gosec // The surrogate is a UTF-16 code unit.
				out = f.order.AppendUint16(out, uint16(lo)) //nolint:gosec // The surrogate is a UTF-16 code unit.
			}
		default:
			b, ok := charmap.Windows1251.EncodeRune(r)
			if !ok {
				return nil, fmt.Errorf("%w: %q cannot be represented in %s", ErrSource, r, f.encoding)
			}
			out = append(out, b)
		}
		if len(out) > MaxFileBytes {
			return nil, ErrResultTooLarge
		}
	}
	return out, nil
}

// SetTable writes existing CSV or TSV fields, using the same delimiter and address rules as ReadTable.
// A write to an absent field is refused. When an address repeats, the last write wins.
func SetTable(data []byte, delimiter rune, writes []CellWrite) ([]byte, error) {
	f, err := openEditableText(data)
	if err != nil {
		return nil, err
	}
	if len(writes) > MaxFileEdits {
		return nil, ErrResultTooLarge
	}
	byRow := make(map[int]map[int]string)
	for _, w := range writes {
		if !validFileCell(w.Row, w.Col) || !validReplacement(w.Value) {
			return nil, fmt.Errorf("%w: invalid field write at row %d, column %d", ErrSource, w.Row, w.Col)
		}
		if byRow[w.Row] == nil {
			byRow[w.Row] = make(map[int]string)
		}
		byRow[w.Row][w.Col] = w.Value
	}
	if delimiter == 0 {
		delimiter = guessDelimiter(f.text)
	}
	patches, err := tablePatches(f.text, delimiter, byRow)
	if err != nil {
		return nil, err
	}
	out, _, err := f.edited(patches)
	return out, err
}

func validFileCell(row, col int) bool {
	return row >= 1 && row <= maxRow && col >= 1 && col <= maxColumn
}

func validReplacement(s string) bool {
	return utf8.ValidString(s) && !binaryText(s)
}

type csvPositions struct {
	text         string
	line, offset int
}

func (p *csvPositions) field(r *csv.Reader, col int) int {
	line, column := r.FieldPos(col)
	for p.line < line {
		p.offset += strings.IndexByte(p.text[p.offset:], '\n') + 1
		p.line++
	}
	return p.offset + column - 1
}

func tablePatches(s string, delimiter rune, byRow map[int]map[int]string) ([]textPatch, error) {
	r := csv.NewReader(strings.NewReader(s))
	r.Comma, r.FieldsPerRecord, r.LazyQuotes, r.ReuseRecord = delimiter, -1, true, true
	pos := csvPositions{text: s, line: 1}
	var patches []textPatch
	var missing []string
	cells, delta := 0, 0
	for row := 1; ; row++ {
		fields, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrNotDocument, err)
		}
		for _, field := range fields {
			if field != "" {
				cells++
			}
		}
		if cells > MaxCells {
			return nil, ErrTooLarge
		}
		if values := byRow[row]; len(values) != 0 {
			for col, value := range values {
				if col <= len(fields) && (fields[col-1] == "") != (value == "") {
					if value == "" {
						delta--
					} else {
						delta++
					}
				}
			}
			patches, missing = patchRecord(patches, missing, &pos, r, row, fields, values)
			delete(byRow, row)
		}
	}
	if cells+delta > MaxCells {
		return nil, ErrResultTooLarge
	}
	for row, values := range byRow {
		for col := range values {
			missing = append(missing, CellRef(row, col))
		}
	}
	if len(missing) != 0 {
		slices.Sort(missing)
		return nil, fmt.Errorf("%w: missing fields %s", ErrSource, strings.Join(missing, ", "))
	}
	return patches, nil
}

func patchRecord(patches []textPatch, missing []string, pos *csvPositions, r *csv.Reader, row int, fields []string, values map[int]string) (updated []textPatch, unmatched []string) {
	cols := make([]int, 0, len(values))
	for col := range values {
		cols = append(cols, col)
	}
	slices.Sort(cols)
	end := int(r.InputOffset())
	if end > 0 && pos.text[end-1] == '\n' {
		end--
	}
	if end > 0 && pos.text[end-1] == '\r' {
		end--
	}
	for _, col := range cols {
		if col > len(fields) {
			missing = append(missing, CellRef(row, col))
			continue
		}
		value := values[col]
		if value == fields[col-1] {
			continue
		}
		from, to := pos.field(r, col-1), end
		if col < len(fields) {
			to = pos.field(r, col) - utf8.RuneLen(r.Comma)
		}
		patches = append(patches, textPatch{byteSpan{from, to}, quoteField(value, r.Comma, len(fields) == 1)})
	}
	return patches, missing
}

func quoteField(value string, delimiter rune, single bool) string {
	first, _ := utf8.DecodeRuneInString(value)
	if (single && value == "") || value == `\.` || unicode.IsSpace(first) ||
		strings.ContainsRune(value, delimiter) || strings.ContainsAny(value, "\"\r\n") {
		return "\"" + strings.ReplaceAll(value, "\"", "\"\"") + "\""
	}
	return value
}

// EditText applies edits to the original text. Matches of one literal are nonoverlapping;
// edits targeting overlapping spans are refused. The original line endings and encoding are kept.
func EditText(data []byte, edits []TextEdit) ([]byte, error) {
	f, err := openEditableText(data)
	if err != nil {
		return nil, err
	}
	if len(edits) > MaxFileEdits {
		return nil, ErrResultTooLarge
	}
	lines, needles, err := textTargets(edits)
	if err != nil {
		return nil, err
	}
	patches, err := linePatches(f.text, edits, lines)
	if err != nil {
		return nil, err
	}
	patches, err = matchText(f.text, edits, needles, patches)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(patches, func(a, b textPatch) int { return a.start - b.start })
	for i := 1; i < len(patches); i++ {
		if patches[i-1].end > patches[i].start || patches[i-1].start == patches[i].start {
			return nil, fmt.Errorf("%w: overlapping text edits", ErrSource)
		}
	}
	out, newText, err := f.edited(patches)
	if err != nil {
		return nil, err
	}
	if !lineEndings(f.text, newText) || trailingLineEnd(f.text) != trailingLineEnd(newText) {
		return nil, fmt.Errorf("%w: text edits change the line endings", ErrSource)
	}
	return out, nil
}

func textTargets(edits []TextEdit) (byRow map[int]int, byTitle map[string]int, targetErr error) {
	lines, needles := make(map[int]int), make(map[string]int)
	findBytes := 0
	for i, edit := range edits {
		if edit.Line < 0 || (edit.Line > 0) == (edit.Find != "") ||
			!utf8.ValidString(edit.Find) || !validReplacement(edit.Text) || !lineEndings(edit.Find, edit.Text) {
			return nil, nil, fmt.Errorf("%w: invalid text edit %d", ErrSource, i+1)
		}
		_, sameLine := lines[edit.Line]
		_, sameFind := needles[edit.Find]
		if sameLine || sameFind {
			return nil, nil, fmt.Errorf("%w: repeated target of text edit %d", ErrSource, i+1)
		}
		if edit.Line > 0 {
			lines[edit.Line] = i
		} else {
			findBytes += len(edit.Find)
			if findBytes > MaxTextSourceBytes {
				return nil, nil, ErrTooLarge
			}
			needles[edit.Find] = i
		}
	}
	return lines, needles, nil
}

func nextLineEnd(s string) (offset, size int) {
	i := strings.IndexAny(s, "\r\n")
	if i < 0 {
		return len(s), 0
	}
	if s[i] == '\r' && i+1 < len(s) && s[i+1] == '\n' {
		return i, 2
	}
	return i, 1
}

func trailingLineEnd(s string) bool {
	return strings.HasSuffix(s, "\n") || strings.HasSuffix(s, "\r")
}

func lineEndings(a, b string) bool {
	for {
		i, n := nextLineEnd(a)
		j, m := nextLineEnd(b)
		if a[i:i+n] != b[j:j+m] {
			return false
		}
		if n == 0 {
			return true
		}
		a, b = a[i+n:], b[j+m:]
	}
}

func linePatches(s string, edits []TextEdit, lines map[int]int) ([]textPatch, error) {
	var patches []textPatch
	row := 0
	for offset := 0; offset < len(s); {
		row++
		if row > MaxTextLines {
			return nil, ErrTooLarge
		}
		i, n := nextLineEnd(s[offset:])
		if edit, ok := lines[row]; ok {
			patches = append(patches, textPatch{byteSpan{offset, offset + i}, edits[edit].Text})
		}
		offset += i + n
	}
	for i, edit := range edits {
		if edit.Line > row {
			return nil, fmt.Errorf("%w: text edit %d targets missing line %d", ErrSource, i+1, edit.Line)
		}
	}
	return patches, nil
}

// textMatch is a node of an Aho–Corasick matcher. Suffix links reuse partial matches across literals.
type textMatch struct {
	next        map[byte]*textMatch
	one         *textMatch
	fail, match *textMatch
	edit        int
	edge        byte
}

func newTextMatcher(needles map[string]int) *textMatch {
	root := &textMatch{edit: -1}
	for s, edit := range needles {
		node := root
		for i := range len(s) {
			b := s[i]
			child := node.child(b)
			if child == nil {
				child = &textMatch{edit: -1, edge: b}
				node.addChild(child)
			}
			node = child
		}
		node.edit = edit
	}
	queue := []*textMatch{root}
	for i := 0; i < len(queue); i++ {
		node := queue[i]
		n := len(queue)
		if node.one != nil {
			queue = append(queue, node.one)
		}
		for _, child := range node.next {
			queue = append(queue, child)
		}
		for _, child := range queue[n:] {
			child.fail = root
			if node != root {
				child.fail = node.fail.step(root, child.edge)
			}
			child.match = child.fail.match
			if child.fail.edit >= 0 {
				child.match = child.fail
			}
		}
	}
	return root
}

func (node *textMatch) addChild(child *textMatch) {
	switch {
	case node.next != nil:
		node.next[child.edge] = child
	case node.one == nil:
		node.one = child
	default:
		node.next = map[byte]*textMatch{node.one.edge: node.one, child.edge: child}
		node.one = nil
	}
}

func (node *textMatch) child(b byte) *textMatch {
	if node.one != nil && node.one.edge == b {
		return node.one
	}
	return node.next[b]
}

func (node *textMatch) step(root *textMatch, b byte) *textMatch {
	for node != root {
		if next := node.child(b); next != nil {
			return next
		}
		node = node.fail
	}
	if next := root.child(b); next != nil {
		return next
	}
	return root
}

func matchText(s string, edits []TextEdit, needles map[string]int, patches []textPatch) ([]textPatch, error) {
	if len(needles) == 0 {
		return patches, nil
	}
	root := newTextMatcher(needles)
	node := root
	ends := make([]int, len(edits))
	for i := range len(s) {
		node = node.step(root, s[i])
		for hit := node; hit != nil; hit = hit.match {
			if hit.edit < 0 {
				continue
			}
			edit := edits[hit.edit]
			from := i + 1 - len(edit.Find)
			if from < ends[hit.edit] {
				continue
			}
			ends[hit.edit] = i + 1
			patches = append(patches, textPatch{byteSpan{from, i + 1}, edit.Text})
			if len(patches) > MaxFileEdits {
				return nil, ErrResultTooLarge
			}
		}
	}
	for i, edit := range edits {
		if edit.Find != "" && ends[i] == 0 {
			return nil, fmt.Errorf("%w: text edit %d finds no match", ErrSource, i+1)
		}
	}
	return patches, nil
}
