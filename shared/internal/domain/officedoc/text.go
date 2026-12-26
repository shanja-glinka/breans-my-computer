package officedoc

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
)

// MaxTextLines bounds the lines of a text file the package reads.
const MaxTextLines = 1_000_000

// ErrBinary is returned for a file that is not text: it holds NUL bytes or control characters, whatever its extension says.
var ErrBinary = errors.New("officedoc: the file is binary, not text")

// The encodings DecodeText tells apart.
const (
	EncodingUTF8    = "UTF-8"
	EncodingUTF8BOM = "UTF-8 с BOM"
	EncodingUTF16   = "UTF-16"
	EncodingWin1251 = "Windows-1251"
)

const (
	// maxControlShare is the share of control characters, one in this many, above which a text is binary.
	maxControlShare = 100
	// utf16ProbeBytes is how much of a file without a BOM is looked at for the zero bytes of UTF-16.
	utf16ProbeBytes = 4096
)

// DecodeText decodes the bytes of a text file and names their encoding: UTF-8 (with or without BOM), UTF-16 (by its BOM, or
// by the zero bytes of Latin text without one), otherwise Windows-1251. Bytes that hold NUL or more control characters than
// text has are ErrBinary.
func DecodeText(data []byte) (text, encoding string, err error) {
	if len(data) > MaxFileBytes {
		return "", "", fmt.Errorf("%w: the file is %d bytes, at most %d", ErrTooLarge, len(data), MaxFileBytes)
	}
	if binaryMagic(data) {
		return "", "", ErrBinary
	}
	switch {
	case bytes.HasPrefix(data, []byte("\xef\xbb\xbf")):
		text, encoding = strings.ToValidUTF8(string(data[3:]), "\uFFFD"), EncodingUTF8BOM
	case bytes.HasPrefix(data, []byte("\xff\xfe")):
		text, encoding = decodeUTF16(data[2:], false), EncodingUTF16
	case bytes.HasPrefix(data, []byte("\xfe\xff")):
		text, encoding = decodeUTF16(data[2:], true), EncodingUTF16
	case bytes.IndexByte(data, 0) >= 0:
		big, ok := looksUTF16(data)
		if !ok {
			return "", "", ErrBinary
		}
		text, encoding = decodeUTF16(data, big), EncodingUTF16
	case utf8.Valid(data):
		text, encoding = string(data), EncodingUTF8
	default:
		dec, err := charmap.Windows1251.NewDecoder().Bytes(data)
		if err != nil {
			return "", "", fmt.Errorf("%w: %w", ErrNotDocument, err)
		}
		text, encoding = string(dec), EncodingWin1251
	}
	if binaryText(text) {
		return "", "", ErrBinary
	}
	return text, encoding, nil
}

func decodeUTF16(b []byte, big bool) string {
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		if big {
			u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
		} else {
			u = append(u, uint16(b[i+1])<<8|uint16(b[i]))
		}
	}
	return string(utf16.Decode(u))
}

// looksUTF16 tells UTF-16 without a BOM by its zero bytes: in Latin text every other byte is zero.
func looksUTF16(data []byte) (big, ok bool) {
	n := min(len(data), utf16ProbeBytes) &^ 1
	if n < 4 {
		return false, false
	}
	even, odd := 0, 0
	for i := 0; i < n; i += 2 {
		if data[i] == 0 {
			even++
		}
		if data[i+1] == 0 {
			odd++
		}
	}
	pairs := n / 2
	switch {
	case odd*10 >= pairs*4 && even*20 <= pairs:
		return false, true
	case even*10 >= pairs*4 && odd*20 <= pairs:
		return true, true
	}
	return false, false
}

// binaryMagic reports bytes that start as a known binary format: images (PNG, JPEG, GIF, TIFF, binary PBM/PGM/PPM),
// documents (PDF, a zip archive as .docx and .xlsx are, the old .doc and .xls), archives and programs.
func binaryMagic(data []byte) bool {
	for _, m := range []string{
		"\x89PNG", "\xff\xd8\xff", "GIF87a", "GIF89a", "II*\x00", "MM\x00*", "%PDF-", "PK\x03\x04", "\xd0\xcf\x11\xe0",
		"\x1f\x8b", "7z\xbc\xaf", "Rar!", "\x7fELF", "OggS", "RIFF", "\xca\xfe\xba\xbe", "\xcf\xfa\xed\xfe",
	} {
		if bytes.HasPrefix(data, []byte(m)) {
			return true
		}
	}
	// A binary portable bitmap: "P4", "P5" or "P6", white space, then a digit of its width or a comment.
	return len(data) > 3 && data[0] == 'P' && data[1] >= '4' && data[1] <= '6' && isPDFSpace(data[2]) &&
		((data[3] >= '0' && data[3] <= '9') || data[3] == '#')
}

// binaryText reports a text with NUL or with control characters, at least one in maxControlShare (tabs, line and page
// breaks and the escape character are text): in a short file one control character among a few letters is enough.
func binaryText(s string) bool {
	controls, runes := 0, 0
	for _, r := range s {
		runes++
		switch {
		case r == 0:
			return true
		case r == '\t' || r == '\n' || r == '\r' || r == '\f' || r == '\v' || r == 0x1b:
		case r < 0x20 || r == 0x7f:
			controls++
		}
	}
	return controls > 0 && controls*maxControlShare >= runes
}

// TextFile is a text file by lines.
type TextFile struct {
	// Lines are the lines of the file without their ends (LF, CRLF or CR); a final line end does not start a line.
	Lines []string
	// Encoding names the encoding the file was decoded from.
	Encoding string
}

// ReadText reads a text file by lines: DecodeText, then at most MaxTextLines lines.
func ReadText(data []byte) (*TextFile, error) {
	text, enc, err := DecodeText(data)
	if err != nil {
		return nil, err
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.TrimSuffix(text, "\n")
	if strings.Count(text, "\n") >= MaxTextLines {
		return nil, fmt.Errorf("%w: more than %d lines", ErrTooLarge, MaxTextLines)
	}
	f := &TextFile{Encoding: enc}
	if text != "" {
		f.Lines = strings.Split(text, "\n")
	}
	return f, nil
}

// Blocks are the lines from from to to (from one, both included; to below from is the last line) as numbered blocks.
func (f *TextFile) Blocks(from, to int) []Block {
	if to < from || to > len(f.Lines) {
		to = len(f.Lines)
	}
	if from < 1 || from > to {
		return nil
	}
	out := make([]Block, 0, to-from+1)
	for i := from; i <= to; i++ {
		out = append(out, Block{Number: i, Text: f.Lines[i-1]})
	}
	return out
}

// Find searches the lines for the needle, compared in the form of [Normalize]; it returns at most MaxHits lines and the
// number of all the lines found.
func (f *TextFile) Find(needle string) (hits []Block, total int) {
	n := Normalize(needle)
	for i, line := range f.Lines {
		if !contains(line, n) {
			continue
		}
		total++
		if len(hits) < MaxHits {
			hits = append(hits, Block{Number: i + 1, Text: line})
		}
	}
	return hits, total
}

// Table is a CSV or TSV file as one sheet of cells with addresses, its first row the headers.
type Table struct {
	// Rows and Cols are the rows of the file and the most cells a row of it has.
	Rows, Cols int
	// Ref is the range the table takes, as "A1:F40"; empty for an empty file.
	Ref string
	// Delimiter is the separator of the cells.
	Delimiter rune
	// Encoding names the encoding the file was decoded from.
	Encoding string
	cells    []Cell
}

// ReadTable reads a CSV or TSV file: DecodeText, then records by RFC 4180 with lenient quotes, rows of any length. A zero
// delimiter is guessed from the first line: the most frequent of comma, semicolon and tab. Empty cells are not kept; at
// most MaxCells cells.
func ReadTable(data []byte, delimiter rune) (*Table, error) {
	text, enc, err := DecodeText(data)
	if err != nil {
		return nil, err
	}
	if delimiter == 0 {
		delimiter = guessDelimiter(text)
	}
	r := csv.NewReader(strings.NewReader(text))
	r.Comma, r.FieldsPerRecord, r.LazyQuotes, r.ReuseRecord = delimiter, -1, true, true
	t := &Table{Delimiter: delimiter, Encoding: enc}
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrNotDocument, err)
		}
		t.Rows++
		t.Cols = max(t.Cols, len(rec))
		for c, v := range rec {
			if v == "" {
				continue
			}
			if len(t.cells) >= MaxCells {
				return nil, fmt.Errorf("%w: more than %d cells", ErrTooLarge, MaxCells)
			}
			t.cells = append(t.cells, Cell{Ref: CellRef(t.Rows, c+1), Row: t.Rows, Col: c + 1, Value: v, delimiter: delimiter})
		}
	}
	if t.Rows > 0 && t.Cols > 0 {
		t.Ref = Range{Row1: 1, Col1: 1, Row2: t.Rows, Col2: t.Cols}.String()
	}
	return t, nil
}

// guessRecords is how many records the guess of the delimiter looks at.
const guessRecords = 20

// guessDelimiter picks the separator of a CSV file among comma, semicolon and tab by its first records, counting only the
// signs outside quotes: the one that splits the first record and splits most records into as many cells wins; then the one
// that splits the first record into more cells; a comma when none splits it.
func guessDelimiter(text string) rune {
	cands := []rune{',', ';', '\t'}
	var counts [3][]int
	var cur [3]int
	quoted, open := false, false
	flush := func() {
		for i := range cands {
			counts[i] = append(counts[i], cur[i])
			cur[i] = 0
		}
		open = false
	}
	for _, r := range text {
		switch {
		case r == '"':
			quoted = !quoted
		case quoted:
		case r == '\n':
			flush()
		default:
			for i, c := range cands {
				if r == c {
					cur[i]++
				}
			}
		}
		open = open || r != '\n'
		if len(counts[0]) >= guessRecords {
			break
		}
	}
	if open && len(counts[0]) < guessRecords {
		flush()
	}
	best, bestSame, bestFirst := ',', 0, 0
	for i, c := range cands {
		if len(counts[i]) == 0 || counts[i][0] == 0 {
			continue
		}
		same := 0
		for _, n := range counts[i] {
			if n == counts[i][0] {
				same++
			}
		}
		if same > bestSame || (same == bestSame && counts[i][0] > bestFirst) {
			best, bestSame, bestFirst = c, same, counts[i][0]
		}
	}
	return best
}

// Cells returns the cells inside the range, row by row.
func (t *Table) Cells(r Range) []Cell {
	var out []Cell
	start := sort.Search(len(t.cells), func(i int) bool { return t.cells[i].Row >= r.Row1 })
	for _, c := range t.cells[start:] {
		if c.Row > r.Row2 {
			break
		}
		if c.Col >= r.Col1 && c.Col <= r.Col2 {
			out = append(out, c)
		}
	}
	return out
}

// Find searches the values of the cells for the needle, compared in the form of [Normalize]; it returns at most MaxHits
// cells, each with its whole row, and the number of all the cells found.
func (t *Table) Find(needle string) (hits []Hit, total int) {
	n := Normalize(needle)
	for _, c := range t.cells {
		if !contains(c.Value, n) {
			continue
		}
		total++
		if len(hits) < MaxHits {
			hits = append(hits, Hit{Cell: c, Row: t.Cells(Range{Row1: c.Row, Col1: 1, Row2: c.Row, Col2: maxColumn})})
		}
	}
	return hits, total
}
