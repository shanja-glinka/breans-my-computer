// Package officedoc reads and writes the documents of the library skill "Documents and spreadsheets" (office-docs, D-179):
// Word documents (.docx) by numbered paragraphs and table rows, their template fields {{name}} and their filling, Excel
// workbooks (.xlsx) by sheets and addressed cells, the text of the slides of a presentation (.pptx), the text layer of PDF
// files by pages, text files by lines and CSV or TSV files as tables of addressed cells, and new documents made from
// Markdown or plain text and new workbooks made from CSV.
//
// The package is pure: it works on the bytes it is given and returns bytes, and it never opens a file. It uses the
// standard library and, for the Windows encodings and the composition of accented letters, golang.org/x/text. The parts
// of an archive and the streams of a PDF file are read within bounds (MaxFileBytes, MaxUnpackedBytes, MaxParts,
// MaxPDFObjects) and their names are never used as paths on a disk.
package officedoc

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxFileBytes bounds a document the package reads.
	MaxFileBytes = 25 << 20
	// MaxUnpackedBytes bounds what the package unpacks from one document in all, so a small archive cannot expand into a
	// large one (the bound of the server's extraction, maxXMLPartBytes of domain/attachment).
	MaxUnpackedBytes = 64 << 20
	// MaxParts bounds the number of parts of an archive.
	MaxParts = 4096
	// MaxTextSourceBytes bounds a text a new document is made from (Markdown, plain text, CSV).
	MaxTextSourceBytes = 2 << 20
	// MaxCells bounds the cells read from one workbook, and the cells of a table a new workbook is made from.
	MaxCells = 1_000_000
	// MaxCellTextBytes bounds the text of the cells of one workbook in all, counted as the cells are read: a short shared
	// string that many cells name would otherwise unfold into far more text than the file holds.
	MaxCellTextBytes = 64 << 20
	// MaxMadeBytes bounds the XML of a document the package makes or fills, checked before the XML is written: a value that
	// stands in many fields, a wide table of a few rows or many short paragraphs cannot unfold past it.
	MaxMadeBytes = 32 << 20
)

// ErrTooLarge is returned for a document, a part of it or a source above its bound.
var ErrTooLarge = errors.New("officedoc: the document is larger than allowed")

// ErrNotDocument is returned for bytes that are not a document of the expected kind or are broken.
var ErrNotDocument = errors.New("officedoc: not a document of this kind or a broken one")

// ErrSource is returned for a source text a document cannot be made from.
var ErrSource = errors.New("officedoc: the source cannot be turned into a document")

// ErrResultTooLarge is returned when the document to be made would be larger than MaxMadeBytes; nothing is made.
var ErrResultTooLarge = errors.New("officedoc: the document to be made is larger than allowed")

// ErrMacros is returned for a template that holds macros (a VBA part or a macro-enabled content type): it is not filled.
var ErrMacros = errors.New("officedoc: the template holds macros")

// ErrUnsafePart is returned for a template with a part whose name would be unsafe as a path (absolute, with "..", a backslash
// or a control character): it is not filled, so such a name never reaches a new file.
var ErrUnsafePart = errors.New("officedoc: the template has a part with an unsafe name")

// archive is an opened OOXML package with the budget of the bytes still allowed to be unpacked.
type archive struct {
	zr     *zip.Reader
	files  map[string]*zip.File
	folded map[string]*zip.File
	budget int64
}

func openArchive(data []byte) (*archive, error) {
	if len(data) > MaxFileBytes {
		return nil, fmt.Errorf("%w: the file is %d bytes, at most %d", ErrTooLarge, len(data), MaxFileBytes)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil && (!errors.Is(err, zip.ErrInsecurePath) || zr == nil) {
		// A part name that would be unsafe as a path is no harm here: no part is ever written to a disk.
		return nil, fmt.Errorf("%w: %w", ErrNotDocument, err)
	}
	if len(zr.File) > MaxParts {
		return nil, fmt.Errorf("%w: the archive has %d parts, at most %d", ErrTooLarge, len(zr.File), MaxParts)
	}
	a := &archive{zr: zr, files: make(map[string]*zip.File, len(zr.File)), folded: make(map[string]*zip.File, len(zr.File)), budget: MaxUnpackedBytes}
	for _, f := range zr.File {
		name := strings.TrimPrefix(f.Name, "/")
		if _, ok := a.files[name]; !ok {
			a.files[name] = f
		}
		if _, ok := a.folded[strings.ToLower(name)]; !ok {
			a.folded[strings.ToLower(name)] = f
		}
	}
	return a, nil
}

// file finds a part by its name, then by its name in any case.
func (a *archive) file(name string) *zip.File {
	name = strings.TrimPrefix(name, "/")
	if f, ok := a.files[name]; ok {
		return f
	}
	return a.folded[strings.ToLower(name)]
}

// read unpacks a part within the budget; ok is false when the package has no such part.
func (a *archive) read(name string) (data []byte, ok bool, err error) {
	f := a.file(name)
	if f == nil {
		return nil, false, nil
	}
	if f.UncompressedSize64 > uint64(a.budget) { //nolint:gosec // budget is never negative
		return nil, true, fmt.Errorf("%w: the part %s unpacks to more than %d bytes", ErrTooLarge, f.Name, MaxUnpackedBytes)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, true, fmt.Errorf("%w: %s: %w", ErrNotDocument, f.Name, err)
	}
	defer func() { _ = rc.Close() }()
	data, err = io.ReadAll(io.LimitReader(rc, a.budget+1))
	if err != nil {
		return nil, true, fmt.Errorf("%w: %s: %w", ErrNotDocument, f.Name, err)
	}
	if int64(len(data)) > a.budget {
		return nil, true, fmt.Errorf("%w: the parts unpack to more than %d bytes", ErrTooLarge, MaxUnpackedBytes)
	}
	a.budget -= int64(len(data))
	return data, true, nil
}

// Normalize is the form in which the search compares texts: lower case, every run of white space (a non-breaking
// space among it) one space, no space at the ends. Digits, signs and the order of words stay as they are.
func Normalize(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) || r == '\u00a0' || r == '\u202f' {
			space = b.Len() > 0
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// contains reports whether the normalized needle stands in the text.
func contains(text, needle string) bool {
	return needle != "" && strings.Contains(Normalize(text), needle)
}

// xmlTextLen is the length of xmlText(s), counted without writing it.
func xmlTextLen(s string) int {
	n := 0
	for _, r := range s {
		switch {
		case r == '&':
			n += len("&amp;")
		case r == '<' || r == '>':
			n += len("&lt;")
		case r == '"':
			n += len("&quot;")
		case r == '\t' || r == '\n' || r == '\r':
			n++
		case r < 0x20, r == 0xFFFE, r == 0xFFFF, r >= 0xD800 && r <= 0xDFFF:
		default:
			n += utf8.RuneLen(r)
		}
	}
	return n
}

// xmlText escapes s as the text of an XML element, dropping the characters XML 1.0 cannot hold.
func xmlText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '&':
			b.WriteString("&amp;")
		case r == '<':
			b.WriteString("&lt;")
		case r == '>':
			b.WriteString("&gt;")
		case r == '"':
			b.WriteString("&quot;")
		case r == '\t' || r == '\n' || r == '\r':
			b.WriteRune(r)
		case r < 0x20, r == 0xFFFE, r == 0xFFFF, r >= 0xD800 && r <= 0xDFFF:
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
