package officedoc

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

// MaxFieldName bounds the name of a template field in characters.
const MaxFieldName = 80

// Field is a template field: a mark {{name}} of a Word document, with the number of times it stands there.
type Field struct {
	Name  string
	Count int
}

// FillReport tells what filling a template did.
type FillReport struct {
	// Fields are the fields of the template in the order they first stand.
	Fields []Field
	// Filled are the fields that got a value.
	Filled []string
	// Missing are the fields with no value or an empty one: their marks stay in the document as they were.
	Missing []string
	// Unused are the names of values the template has no field for.
	Unused []string
}

var fieldMark = regexp.MustCompile(`\{\{([^{}\r\n]+?)\}\}`)

// fieldName returns the name of a mark's inner text, or "" when it is no field: an empty name or one longer than
// MaxFieldName characters.
func fieldName(inner string) string {
	name := strings.TrimSpace(inner)
	if name == "" || utf8.RuneCountInString(name) > MaxFieldName {
		return ""
	}
	return name
}

// templatePart reports a part of a Word document whose text may hold fields: the body, the headers and the footers.
var templatePart = regexp.MustCompile(`^word/(document|header\d*|footer\d*)\.xml$`)

// textNode is one w:t element of a part: where its start tag begins, where its text begins and ends, and the text.
type textNode struct {
	tagStart, contentStart, contentEnd int
	text                               string
}

// paraNodes is one paragraph of a part: the indexes of its text nodes in the order they stand.
type paraNodes []int

// scanPart finds the text nodes of a part and the paragraphs they belong to; a node belongs to its innermost paragraph.
func scanPart(raw []byte) ([]textNode, []paraNodes, error) {
	d := xml.NewDecoder(bytes.NewReader(raw))
	var (
		nodes    []textNode
		paras    []paraNodes
		stack    []int
		fallback int
	)
	for {
		before := int(d.InputOffset())
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return nodes, paras, nil
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %w", ErrNotDocument, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch {
			case t.Name.Space == nsMC && t.Name.Local == "Fallback":
				fallback++
			case fallback > 0 || t.Name.Space != nsW:
			case t.Name.Local == "p":
				paras = append(paras, nil)
				stack = append(stack, len(paras)-1)
			case t.Name.Local == "t" && len(stack) > 0:
				n := textNode{tagStart: before, contentStart: int(d.InputOffset())}
				var text strings.Builder
				for {
					at := int(d.InputOffset())
					inner, err := d.Token()
					if err != nil {
						return nil, nil, fmt.Errorf("%w: %w", ErrNotDocument, err)
					}
					if cd, ok := inner.(xml.CharData); ok {
						text.Write(cd)
						continue
					}
					if _, ok := inner.(xml.EndElement); ok {
						n.contentEnd = at
						break
					}
					return nil, nil, fmt.Errorf("%w: an element inside w:t", ErrNotDocument)
				}
				n.text = text.String()
				top := stack[len(stack)-1]
				paras[top] = append(paras[top], len(nodes))
				nodes = append(nodes, n)
			}
		case xml.EndElement:
			switch {
			case t.Name.Space == nsMC && t.Name.Local == "Fallback":
				fallback--
			case fallback == 0 && t.Name.Space == nsW && t.Name.Local == "p" && len(stack) > 0:
				stack = stack[:len(stack)-1]
			}
		}
	}
}

// match is one mark found in the joined text of a paragraph.
type match struct {
	start, end int // byte offsets in the joined text
	name       string
}

// paragraphMarks joins the texts of the nodes of a paragraph and finds its marks; starts are the offsets of the nodes.
func paragraphMarks(nodes []textNode, p paraNodes) (starts []int, found []match) {
	var b strings.Builder
	starts = make([]int, len(p))
	for i, idx := range p {
		starts[i] = b.Len()
		b.WriteString(nodes[idx].text)
	}
	joined := b.String()
	if !strings.Contains(joined, "{{") {
		return starts, nil
	}
	for _, m := range fieldMark.FindAllStringSubmatchIndex(joined, -1) {
		if name := fieldName(joined[m[2]:m[3]]); name != "" {
			found = append(found, match{start: m[0], end: m[1], name: name})
		}
	}
	return starts, found
}

// templateParts returns the names of the parts of a package that may hold fields, the body first.
func templateParts(a *archive) []string {
	var names []string
	for _, f := range a.zr.File {
		name := strings.TrimPrefix(f.Name, "/")
		if templatePart.MatchString(name) && a.file(name) == f {
			names = append(names, name)
		}
	}
	sort.SliceStable(names, func(i, j int) bool { return names[i] == "word/document.xml" && names[j] != "word/document.xml" })
	return names
}

// DocxFields lists the fields of a Word template — marks {{name}} in the body, the headers and the footers, also a mark
// split between runs of one paragraph — in the order they first stand, with their counts.
func DocxFields(data []byte) ([]Field, error) {
	a, err := openArchive(data)
	if err != nil {
		return nil, err
	}
	if a.file("word/document.xml") == nil {
		return nil, fmt.Errorf("%w: no word/document.xml", ErrNotDocument)
	}
	var fields []Field
	at := map[string]int{}
	for _, name := range templateParts(a) {
		raw, _, err := a.read(name)
		if err != nil {
			return nil, err
		}
		nodes, paras, err := scanPart(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		for _, p := range paras {
			_, found := paragraphMarks(nodes, p)
			for _, m := range found {
				if i, ok := at[m.name]; ok {
					fields[i].Count++
					continue
				}
				at[m.name] = len(fields)
				fields = append(fields, Field{Name: m.name, Count: 1})
			}
		}
	}
	return fields, nil
}

// FillDocx makes a new Word document from a template: every mark {{name}} with a non-empty value gets the value, written
// with the formatting of the run the mark begins in; a line break of a value becomes a line break of the document and a tab
// a tab. The rest of the package is copied as it is. A mark without a value stays as it was and is reported in Missing.
//
// A template with macros is refused with [ErrMacros], one with a part whose name is unsafe as a path with [ErrUnsafePart]; the
// parts with fields and the values written into them are bounded by [MaxMadeBytes] before anything is written
// ([ErrResultTooLarge]). The relationships of the package, its hyperlinks among them, are copied as they are.
func FillDocx(data []byte, values map[string]string) ([]byte, FillReport, error) {
	a, err := openArchive(data)
	if err != nil {
		return nil, FillReport{}, err
	}
	if a.file("word/document.xml") == nil {
		return nil, FillReport{}, fmt.Errorf("%w: no word/document.xml", ErrNotDocument)
	}
	if err := checkFillable(a); err != nil {
		return nil, FillReport{}, err
	}
	var report FillReport
	at := map[string]int{}
	changed := map[string][]byte{}
	budget := MaxMadeBytes
	for _, name := range templateParts(a) {
		raw, _, err := a.read(name)
		if err != nil {
			return nil, FillReport{}, err
		}
		if budget -= len(raw); budget < 0 {
			return nil, FillReport{}, fmt.Errorf("%w: the parts with fields are larger than %d bytes", ErrResultTooLarge, MaxMadeBytes)
		}
		out, err := fillPart(raw, values, &report, at, &budget)
		if err != nil {
			return nil, FillReport{}, fmt.Errorf("%s: %w", name, err)
		}
		if out != nil {
			changed[name] = out
		}
	}
	for _, f := range report.Fields {
		if strings.TrimSpace(values[f.Name]) == "" {
			report.Missing = append(report.Missing, f.Name)
		} else {
			report.Filled = append(report.Filled, f.Name)
		}
	}
	for name := range values {
		if _, ok := at[name]; !ok {
			report.Unused = append(report.Unused, name)
		}
	}
	slices.Sort(report.Unused)
	packed, err := repack(a, changed)
	if err != nil {
		return nil, FillReport{}, err
	}
	return packed, report, nil
}

// checkFillable refuses a template that holds macros — a VBA part, or a content type of a macro-enabled document — and one with
// a part whose name would be unsafe as a path: absolute, with a drive letter, with "." or ".." as a segment or an empty one, with a
// backslash, a control character or bytes that are not UTF-8. Such a part would otherwise go on into the new file.
func checkFillable(a *archive) error {
	for _, f := range a.zr.File {
		if unsafePartName(f.Name) {
			return fmt.Errorf("%w: %q", ErrUnsafePart, f.Name)
		}
		lower := strings.ToLower(f.Name)
		if strings.Contains(lower, "vbaproject") || strings.Contains(lower, "vbadata") {
			return fmt.Errorf("%w: the part %s", ErrMacros, f.Name)
		}
	}
	types, ok, err := a.read("[Content_Types].xml")
	if err != nil {
		return err
	}
	if ok {
		lower := bytes.ToLower(types)
		if bytes.Contains(lower, []byte("macroenabled")) || bytes.Contains(lower, []byte("vbaproject")) {
			return fmt.Errorf("%w: a macro-enabled content type", ErrMacros)
		}
	}
	return nil
}

// unsafePartName reports a name of a part of an archive that would be unsafe as a path.
func unsafePartName(name string) bool {
	if name == "" || !utf8.ValidString(name) || strings.HasPrefix(name, "/") || strings.ContainsRune(name, '\\') {
		return true
	}
	if len(name) >= 2 && name[1] == ':' && (name[0]|0x20 >= 'a' && name[0]|0x20 <= 'z') {
		return true
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return true
		}
	}
	for seg := range strings.SplitSeq(strings.TrimSuffix(name, "/"), "/") {
		if seg == "" || seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

// fillCost is at most how many bytes the XML of a value takes in a node whose tag name has qlen bytes: every character escaped
// as its longest entity, every line break and tab closing the text element, adding its own element and opening it again.
func fillCost(value string, qlen int) int {
	marks := strings.Count(value, "\n") + strings.Count(value, "\r") + strings.Count(value, "\t")
	return 6*len(value) + marks*(3*qlen+48)
}

// fillPart replaces the marks of one part and counts its fields into the report; it returns nil when nothing changed. Each
// value it writes is taken from budget before it is written, and a value that does not fit is [ErrResultTooLarge].
func fillPart(raw []byte, values map[string]string, report *FillReport, at map[string]int, budget *int) ([]byte, error) {
	nodes, paras, err := scanPart(raw)
	if err != nil {
		return nil, err
	}
	texts := make([]string, len(nodes))
	touched := make([]bool, len(nodes))
	for i, n := range nodes {
		texts[i] = n.text
	}
	for _, p := range paras {
		starts, found := paragraphMarks(nodes, p)
		for _, m := range found {
			if i, ok := at[m.name]; ok {
				report.Fields[i].Count++
			} else {
				at[m.name] = len(report.Fields)
				report.Fields = append(report.Fields, Field{Name: m.name, Count: 1})
			}
		}
		// From the last mark to the first, so the offsets of the earlier ones stay true.
		for _, m := range slices.Backward(found) {
			value := values[m.name]
			if strings.TrimSpace(value) == "" {
				continue
			}
			first, last := nodeAt(starts, m.start), nodeAt(starts, m.end-1)
			fi, li := p[first], p[last]
			qlen := len(tagName(raw[nodes[fi].tagStart:nodes[fi].contentStart]))
			if *budget -= fillCost(value, qlen) + 64; *budget < 0 {
				return nil, fmt.Errorf("%w: the values of the fields unfold to more than %d bytes", ErrResultTooLarge, MaxMadeBytes)
			}
			if first == last {
				off := starts[first]
				texts[fi] = texts[fi][:m.start-off] + markValue(value) + texts[fi][m.end-off:]
			} else {
				texts[fi] = texts[fi][:m.start-starts[first]] + markValue(value)
				for j := first + 1; j < last; j++ {
					texts[p[j]] = ""
					touched[p[j]] = true
				}
				texts[li] = texts[li][m.end-starts[last]:]
				touched[li] = true
			}
			touched[fi] = true
		}
	}
	if !slices.Contains(touched, true) {
		return nil, nil
	}
	return writeNodes(raw, nodes, texts, touched, nil), nil
}

// byteSpan is a run of bytes of a part, from start to end.
type byteSpan struct{ start, end int }

// writeNodes writes a part anew: each touched text node with its new text (a private mark of a line break or a tab closes the
// node and adds the element), the cuts left out, every other byte as it was. A cut never overlaps a text node.
func writeNodes(raw []byte, nodes []textNode, texts []string, touched []bool, cuts []byteSpan) []byte {
	type piece struct {
		span byteSpan
		node int // -1 for a cut
	}
	pieces := make([]piece, 0, len(cuts)+len(nodes))
	for _, c := range cuts {
		pieces = append(pieces, piece{span: c, node: -1})
	}
	for i, n := range nodes {
		if touched[i] {
			pieces = append(pieces, piece{span: byteSpan{n.tagStart, n.contentEnd}, node: i})
		}
	}
	slices.SortStableFunc(pieces, func(a, b piece) int { return a.span.start - b.span.start })
	var out bytes.Buffer
	out.Grow(len(raw))
	pos := 0
	for _, pc := range pieces {
		if pc.span.start < pos {
			continue
		}
		out.Write(raw[pos:pc.span.start])
		pos = pc.span.end
		if pc.node < 0 {
			continue
		}
		n := nodes[pc.node]
		qname := tagName(raw[n.tagStart:n.contentStart])
		prefix := ""
		if c := strings.IndexByte(qname, ':'); c >= 0 {
			prefix = qname[:c+1]
		}
		out.WriteString("<" + qname + " xml:space=\"preserve\">")
		out.WriteString(nodeXML(texts[pc.node], prefix))
		if n.contentEnd == n.contentStart && bytes.HasSuffix(raw[n.tagStart:n.contentStart], []byte("/>")) {
			// An empty element written as <w:t/> has no end tag of its own to keep: the new text is closed here.
			out.WriteString("</" + qname + ">")
		}
	}
	out.Write(raw[pos:])
	return out.Bytes()
}

// The private marks a value carries in the text of a node until the node is written: a line break and a tab.
const (
	markBreak = "\x00"
	markTab   = "\x01"
)

// markValue turns the line breaks and tabs of a value into private marks.
func markValue(v string) string {
	v = strings.ReplaceAll(v, "\r\n", "\n")
	v = strings.ReplaceAll(v, "\x00", "")
	v = strings.ReplaceAll(v, "\x01", "")
	v = strings.ReplaceAll(v, "\r", "\n")
	v = strings.ReplaceAll(v, "\n", markBreak)
	return strings.ReplaceAll(v, "\t", markTab)
}

// nodeXML writes the text of a node as XML, a private mark closing the w:t, adding w:br or w:tab and opening it again.
func nodeXML(text, prefix string) string {
	var b strings.Builder
	open := "<" + prefix + "t xml:space=\"preserve\">"
	closing := "</" + prefix + "t>"
	start := 0
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case markBreak[0]:
			b.WriteString(xmlText(text[start:i]) + closing + "<" + prefix + "br/>" + open)
			start = i + 1
		case markTab[0]:
			b.WriteString(xmlText(text[start:i]) + closing + "<" + prefix + "tab/>" + open)
			start = i + 1
		}
	}
	b.WriteString(xmlText(text[start:]))
	return b.String()
}

// tagName reads the qualified name of a start tag.
func tagName(tag []byte) string {
	s := strings.TrimPrefix(string(tag), "<")
	if i := strings.IndexAny(s, " \t\r\n/>"); i >= 0 {
		s = s[:i]
	}
	return s
}

// nodeAt returns the index of the node whose text holds the byte at offset.
func nodeAt(starts []int, offset int) int {
	i := sort.Search(len(starts), func(i int) bool { return starts[i] > offset }) - 1
	return max(i, 0)
}

// repack copies a package part by part in its order, the changed parts written anew.
func repack(a *archive, changed map[string][]byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range a.zr.File {
		name := strings.TrimPrefix(f.Name, "/")
		if data, ok := changed[name]; ok && a.file(name) == f {
			w, err := zw.CreateHeader(&zip.FileHeader{Name: f.Name, Method: zip.Deflate, Modified: f.Modified})
			if err != nil {
				return nil, err
			}
			if _, err := w.Write(data); err != nil {
				return nil, err
			}
			continue
		}
		r, err := f.OpenRaw()
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrNotDocument, err)
		}
		header := f.FileHeader
		w, err := zw.CreateRaw(&header)
		if err != nil {
			return nil, err
		}
		if _, err := io.Copy(w, r); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrNotDocument, err)
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
