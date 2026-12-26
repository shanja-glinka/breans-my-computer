package officedoc

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
)

// xrefEntry is where an object of a PDF file is: at an offset of the file (kind 1) or in an object stream (kind 2, offset
// is the number of the stream).
type xrefEntry struct {
	kind   byte
	offset int
}

// pdfObjStm is a decoded object stream: the offsets of its objects after first.
type pdfObjStm struct {
	data    []byte
	first   int
	offsets map[int]int
}

// pdfDoc is an opened PDF file: its objects, read when named, and the budgets of the reading.
type pdfDoc struct {
	data    []byte
	xref    map[int]xrefEntry
	trailer pdfDict
	cache   map[int]any
	busy    map[int]bool
	depth   int
	objStms map[int]*pdfObjStm
	forms   map[*pdfStream]*pdfContent
	cmaps   map[*pdfStream]*toUnicode
	fonts   map[pdfRef]*pdfFont
	plain   *pdfFont
	// scanned is set once the file has been searched for its objects; found and inStm are what the search found.
	scanned bool
	found   map[int]int
	inStm   map[int]int
	// budget is what streams may still unpack to; work and text count the reading of the pages.
	budget int64
	work   int
	text   int
	// textLimit bounds text: MaxCellTextBytes (a test sets a smaller one).
	textLimit int
	err       error
}

// maxPDFResolve bounds objects resolved inside one another.
const maxPDFResolve = 64

func openPDF(data []byte) (*pdfDoc, error) {
	if len(data) > MaxFileBytes {
		return nil, fmt.Errorf("%w: the file is %d bytes, at most %d", ErrTooLarge, len(data), MaxFileBytes)
	}
	if !bytes.Contains(data[:min(len(data), 1024)], []byte("%PDF-")) {
		return nil, fmt.Errorf("%w: no PDF header", ErrNotDocument)
	}
	d := &pdfDoc{
		data: data, xref: map[int]xrefEntry{}, cache: map[int]any{}, busy: map[int]bool{}, objStms: map[int]*pdfObjStm{},
		forms: map[*pdfStream]*pdfContent{}, cmaps: map[*pdfStream]*toUnicode{}, fonts: map[pdfRef]*pdfFont{}, budget: MaxUnpackedBytes, textLimit: MaxCellTextBytes,
	}
	if err := d.readXrefChain(); err != nil || d.trailer["Root"] == nil {
		// A broken or missing cross-reference table: the objects are found by searching the file, as readers do.
		d.scan()
	}
	if d.err != nil {
		return nil, d.err
	}
	if d.trailer["Encrypt"] != nil {
		return nil, ErrEncrypted
	}
	return d, nil
}

// fail keeps the first error that ends the reading of the whole file.
func (d *pdfDoc) fail(err error) {
	if d.err == nil {
		d.err = err
	}
}

func (d *pdfDoc) setXref(num int, e xrefEntry) {
	if _, ok := d.xref[num]; !ok {
		d.xref[num] = e
	}
}

// readXrefChain reads the cross-reference sections from the last one back through Prev; a newer section wins.
func (d *pdfDoc) readXrefChain() error {
	tail := d.data[max(0, len(d.data)-4096):]
	i := bytes.LastIndex(tail, []byte("startxref"))
	if i < 0 {
		return errPDFSyntax
	}
	l := &pdfLexer{b: tail, pos: i + len("startxref")}
	v, _ := l.next(0)
	off, ok := v.(int)
	if !ok {
		return errPDFSyntax
	}
	seen := map[int]bool{}
	for range 64 {
		if seen[off] {
			break
		}
		seen[off] = true
		trailer, err := d.readXrefSection(off)
		if err != nil {
			return err
		}
		if d.trailer == nil {
			d.trailer = pdfDict{}
		}
		for k, v := range trailer {
			if _, ok := d.trailer[k]; !ok {
				d.trailer[k] = v
			}
		}
		if stm, ok := trailer["XRefStm"].(int); ok && !seen[stm] {
			seen[stm] = true
			_, _ = d.readXrefSection(stm) // a hybrid file: the stream adds the objects of object streams
		}
		prev, ok := trailer["Prev"].(int)
		if !ok {
			break
		}
		off = prev
	}
	if d.trailer == nil {
		return errPDFSyntax
	}
	return nil
}

// readXrefSection reads a cross-reference table with its trailer or a cross-reference stream at off.
func (d *pdfDoc) readXrefSection(off int) (pdfDict, error) {
	if off < 0 || off >= len(d.data) {
		return nil, errPDFSyntax
	}
	l := &pdfLexer{b: d.data, pos: off}
	l.skip()
	if !bytes.HasPrefix(d.data[l.pos:], []byte("xref")) {
		return d.readXrefStream(off)
	}
	l.pos += len("xref")
	for {
		v, err := l.next(0)
		if err != nil {
			return nil, errPDFSyntax
		}
		if kw, ok := v.(pdfKeyword); ok && kw == "trailer" {
			t, err := l.next(0)
			dict, ok := t.(pdfDict)
			if err != nil || !ok {
				return nil, errPDFSyntax
			}
			return dict, nil
		}
		c, _ := l.next(0)
		first, ok1 := v.(int)
		count, ok2 := c.(int)
		if !ok1 || !ok2 || first < 0 || count < 0 || first > MaxPDFObjects || count > MaxPDFObjects-first {
			return nil, errPDFSyntax
		}
		for k := range count {
			o, _ := l.next(0)
			_, _ = l.next(0)
			t, _ := l.next(0)
			offset, ok := o.(int)
			if !ok {
				return nil, errPDFSyntax
			}
			if kw, _ := t.(pdfKeyword); kw == "n" {
				d.setXref(first+k, xrefEntry{kind: 1, offset: offset})
			}
		}
	}
}

func (d *pdfDoc) readXrefStream(off int) (pdfDict, error) {
	_, v, err := d.parseIndirect(off)
	s, ok := v.(*pdfStream)
	if err != nil || !ok || nameOf(s.dict["Type"]) != "XRef" {
		return nil, errPDFSyntax
	}
	data, err := d.decode(s)
	if err != nil {
		return nil, err
	}
	ws, _ := s.dict["W"].(pdfArray)
	if len(ws) < 3 {
		return nil, errPDFSyntax
	}
	var w [3]int
	for i := range w {
		n, ok := d.intOf(ws[i])
		if !ok || n < 0 || n > 8 {
			return nil, errPDFSyntax
		}
		w[i] = n
	}
	row := w[0] + w[1] + w[2]
	if row == 0 {
		return nil, errPDFSyntax
	}
	index, _ := s.dict["Index"].(pdfArray)
	if index == nil {
		size, _ := d.intOf(s.dict["Size"])
		index = pdfArray{0, size}
	}
	field := func(b []byte) int {
		v := 0
		for _, c := range b {
			v = v<<8 | int(c)
		}
		return v
	}
	pos := 0
	for i := 0; i+1 < len(index); i += 2 {
		first, ok1 := d.intOf(index[i])
		count, ok2 := d.intOf(index[i+1])
		if !ok1 || !ok2 || first < 0 || count < 0 || first > MaxPDFObjects || count > MaxPDFObjects-first {
			return nil, errPDFSyntax
		}
		for k := 0; k < count && pos+row <= len(data); k++ {
			b := data[pos : pos+row]
			pos += row
			kind := 1
			if w[0] > 0 {
				kind = field(b[:w[0]])
			}
			f2 := field(b[w[0] : w[0]+w[1]])
			switch kind {
			case 1:
				d.setXref(first+k, xrefEntry{kind: 1, offset: f2})
			case 2:
				d.setXref(first+k, xrefEntry{kind: 2, offset: f2})
			}
		}
	}
	return s.dict, nil
}

// scan searches the file for "n g obj" and for trailers: the way to the objects of a file whose cross-reference table is
// broken. The newest definition of an object, the last in the file, wins.
func (d *pdfDoc) scan() {
	d.scanned = true
	d.found, d.inStm = map[int]int{}, map[int]int{}
	data := d.data
	for i := 0; ; {
		j := bytes.Index(data[i:], []byte("obj"))
		if j < 0 {
			break
		}
		at := i + j
		i = at + 3
		if at+3 < len(data) && !isPDFSpace(data[at+3]) && !isPDFDelim(data[at+3]) {
			continue
		}
		k := at
		for k > 0 && isPDFSpace(data[k-1]) {
			k--
		}
		g := k
		for g > 0 && data[g-1] >= '0' && data[g-1] <= '9' {
			g--
		}
		s := g
		for s > 0 && isPDFSpace(data[s-1]) {
			s--
		}
		n := s
		for n > 0 && data[n-1] >= '0' && data[n-1] <= '9' {
			n--
		}
		if g == k || s == g || n == s || s-n > 7 || (n > 0 && !isPDFSpace(data[n-1]) && !isPDFDelim(data[n-1])) {
			continue
		}
		num := 0
		for _, c := range data[n:s] {
			num = num*10 + int(c-'0')
		}
		if num > MaxPDFObjects {
			continue
		}
		d.found[num] = n
	}
	if d.trailer == nil {
		d.trailer = pdfDict{}
	}
	merge := func(t pdfDict) {
		for k, v := range t {
			if _, ok := d.trailer[k]; !ok {
				d.trailer[k] = v
			}
		}
	}
	for end := len(data); d.trailer["Root"] == nil; {
		j := bytes.LastIndex(data[:end], []byte("trailer"))
		if j < 0 {
			break
		}
		l := &pdfLexer{b: data, pos: j + len("trailer"), refs: true}
		if t, err := l.next(0); err == nil {
			merge(dictOf(t))
		}
		end = j
	}
	nums := make([]int, 0, len(d.found))
	for n := range d.found {
		nums = append(nums, n)
	}
	slices.Sort(nums)
	for _, num := range nums {
		_, v, err := d.parseIndirect(d.found[num])
		if err != nil {
			continue
		}
		var dict pdfDict
		switch o := v.(type) {
		case pdfDict:
			dict = o
		case *pdfStream:
			dict = o.dict
		}
		switch nameOf(dict["Type"]) {
		case "XRef":
			merge(dict)
		case "Catalog":
			if d.trailer["Root"] == nil {
				d.trailer["Root"] = pdfRef{num: num}
			}
		case "ObjStm":
			if st := d.objStm(num); st != nil {
				for n := range st.offsets {
					if _, ok := d.found[n]; !ok {
						d.inStm[n] = num
					}
				}
			}
		}
	}
}

// resolve follows references to the object they name; a missing object is null.
func (d *pdfDoc) resolve(v any) any {
	for range maxPDFResolve {
		r, ok := v.(pdfRef)
		if !ok {
			return v
		}
		v = d.object(r.num)
	}
	return nil
}

// intOf is a number as an int within a billion either way.
func (d *pdfDoc) intOf(v any) (int, bool) {
	switch n := d.resolve(v).(type) {
	case int:
		if n >= -1e9 && n <= 1e9 {
			return n, true
		}
	case float64:
		if n >= -1e9 && n <= 1e9 {
			return int(n), true
		}
	}
	return 0, false
}

func (d *pdfDoc) intOr(v any, def int) int {
	if n, ok := d.intOf(v); ok {
		return n
	}
	return def
}

func (d *pdfDoc) object(num int) any {
	if v, ok := d.cache[num]; ok {
		return v
	}
	if d.busy[num] || d.depth >= maxPDFResolve {
		return nil
	}
	d.busy[num] = true
	d.depth++
	v := d.load(num)
	d.depth--
	delete(d.busy, num)
	d.cache[num] = v
	return v
}

func (d *pdfDoc) load(num int) any {
	if e, ok := d.xref[num]; ok {
		if v, ok := d.loadEntry(num, e); ok {
			return v
		}
	}
	if !d.scanned {
		d.scan()
	}
	if off, ok := d.found[num]; ok {
		if v, ok := d.loadEntry(num, xrefEntry{kind: 1, offset: off}); ok {
			return v
		}
	}
	if stm, ok := d.inStm[num]; ok {
		if v, ok := d.loadEntry(num, xrefEntry{kind: 2, offset: stm}); ok {
			return v
		}
	}
	return nil
}

func (d *pdfDoc) loadEntry(num int, e xrefEntry) (any, bool) {
	switch e.kind {
	case 1:
		n, v, err := d.parseIndirect(e.offset)
		if err != nil || n != num {
			return nil, false
		}
		return v, true
	case 2:
		st := d.objStm(e.offset)
		if st == nil {
			return nil, false
		}
		off, ok := st.offsets[num]
		if !ok || off < 0 || st.first+off > len(st.data) {
			return nil, false
		}
		l := &pdfLexer{b: st.data, pos: st.first + off, refs: true}
		v, err := l.next(0)
		if err != nil {
			return nil, false
		}
		return v, true
	}
	return nil, false
}

// objStm decodes the object stream num once.
func (d *pdfDoc) objStm(num int) *pdfObjStm {
	if st, ok := d.objStms[num]; ok {
		return st
	}
	d.objStms[num] = nil
	s, ok := d.object(num).(*pdfStream)
	if !ok {
		return nil
	}
	data, err := d.decode(s)
	if err != nil {
		return nil
	}
	n, ok1 := d.intOf(s.dict["N"])
	first, ok2 := d.intOf(s.dict["First"])
	if !ok1 || !ok2 || n < 0 || n > MaxPDFObjects || first < 0 || first > len(data) {
		return nil
	}
	st := &pdfObjStm{data: data, first: first, offsets: make(map[int]int, min(n, 4096))}
	l := &pdfLexer{b: data[:first]}
	for range n {
		a, err1 := l.next(0)
		b, err2 := l.next(0)
		obj, ok1 := a.(int)
		off, ok2 := b.(int)
		if err1 != nil || err2 != nil || !ok1 || !ok2 {
			break
		}
		if _, dup := st.offsets[obj]; !dup {
			st.offsets[obj] = off
		}
	}
	d.objStms[num] = st
	return st
}

// parseIndirect reads "n g obj" and the object after it at off; a dictionary followed by "stream" is a stream.
func (d *pdfDoc) parseIndirect(off int) (num int, obj any, err error) {
	if off < 0 || off >= len(d.data) {
		return 0, nil, errPDFSyntax
	}
	l := &pdfLexer{b: d.data, pos: off, refs: true}
	a, _ := l.next(0)
	b, _ := l.next(0)
	k, _ := l.next(0)
	num, ok1 := a.(int)
	_, ok2 := b.(int)
	if kw, ok := k.(pdfKeyword); !ok1 || !ok2 || !ok || kw != "obj" {
		return 0, nil, errPDFSyntax
	}
	v, err := l.next(0)
	if err != nil {
		return 0, nil, errPDFSyntax
	}
	dict, ok := v.(pdfDict)
	if !ok {
		return num, v, nil
	}
	l.skip()
	if !bytes.HasPrefix(d.data[l.pos:], []byte("stream")) {
		return num, dict, nil
	}
	start := l.pos + len("stream")
	if start < len(d.data) && d.data[start] == '\r' {
		start++
	}
	if start < len(d.data) && d.data[start] == '\n' {
		start++
	}
	return num, &pdfStream{dict: dict, raw: d.streamData(dict, start)}, nil
}

// streamData is the data of a stream from start: Length bytes when "endstream" follows them, else up to "endstream".
func (d *pdfDoc) streamData(dict pdfDict, start int) []byte {
	if n, ok := d.intOf(dict["Length"]); ok && n >= 0 && n <= len(d.data)-start {
		l := &pdfLexer{b: d.data, pos: start + n}
		l.skip()
		if bytes.HasPrefix(d.data[l.pos:], []byte("endstream")) {
			return d.data[start : start+n]
		}
	}
	end := bytes.Index(d.data[start:], []byte("endstream"))
	if end < 0 {
		return d.data[start:]
	}
	raw := bytes.TrimSuffix(d.data[start:start+end], []byte("\n"))
	return bytes.TrimSuffix(raw, []byte("\r"))
}

// filters are the filters of a stream and their parameters.
func (d *pdfDoc) filters(dict pdfDict) ([]pdfName, []pdfDict) {
	var (
		names []pdfName
		parms []pdfDict
	)
	switch f := d.resolve(dict["Filter"]).(type) {
	case pdfName:
		names = []pdfName{f}
	case pdfArray:
		for _, x := range f {
			names = append(names, nameOf(d.resolve(x)))
		}
	}
	p := dict["DecodeParms"]
	if p == nil {
		p = dict["DP"]
	}
	switch v := d.resolve(p).(type) {
	case pdfDict:
		parms = []pdfDict{v}
	case pdfArray:
		for _, x := range v {
			parms = append(parms, dictOf(d.resolve(x)))
		}
	}
	return names, parms
}

// errPDFFilter is a stream in a filter the reader does not decode (an image filter, a crypt filter).
var errPDFFilter = errors.New("officedoc: a PDF filter that is not read")

// decode unpacks the data of a stream through its filters within the budget of the file.
func (d *pdfDoc) decode(s *pdfStream) ([]byte, error) {
	names, parms := d.filters(s.dict)
	if len(names) > 8 {
		return nil, fmt.Errorf("%w: more than 8 filters", errPDFSyntax)
	}
	data := s.raw
	if len(names) == 0 {
		// A stream without filters costs its length each time it is used, like an unpacked one: a page that names one large
		// stream many times cannot join past the budget.
		return data, d.charge(len(data))
	}
	for i, f := range names {
		var p pdfDict
		if i < len(parms) {
			p = parms[i]
		}
		var err error
		switch f {
		case "FlateDecode", "Fl":
			if data, err = inflate(data, d.budget); err == nil {
				data, err = d.unpredict(data, p)
			}
		case "LZWDecode", "LZW":
			if data, err = lzwDecode(data, d.intOr(p["EarlyChange"], 1), d.budget); err == nil {
				data, err = d.unpredict(data, p)
			}
		case "ASCII85Decode", "A85":
			data, err = ascii85Decode(data, d.budget)
		case "ASCIIHexDecode", "AHx":
			data = asciiHexDecode(data)
		case "RunLengthDecode", "RL":
			data, err = runLengthDecode(data, d.budget)
		default:
			return nil, fmt.Errorf("%w: %s", errPDFFilter, f)
		}
		if err != nil {
			if errors.Is(err, ErrTooLarge) {
				d.fail(err)
			}
			return nil, err
		}
		if err := d.charge(len(data)); err != nil {
			return nil, err
		}
	}
	return data, nil
}

// charge takes n bytes from the budget of what streams unpack to; past it the reading ends with ErrTooLarge.
func (d *pdfDoc) charge(n int) error {
	d.budget -= int64(n)
	if d.budget < 0 {
		err := fmt.Errorf("%w: the streams unpack to more than %d bytes", ErrTooLarge, MaxUnpackedBytes)
		d.fail(err)
		return err
	}
	return nil
}
