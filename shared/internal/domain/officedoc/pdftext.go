package officedoc

import (
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
)

// pdfMatrix is a matrix of PDF [a b c d e f].
type pdfMatrix [6]float64

var identityMatrix = pdfMatrix{1, 0, 0, 1, 0, 0} //nolint:gochecknoglobals // a fixed value, never written

// mul is m × n.
func (m pdfMatrix) mul(n pdfMatrix) pdfMatrix {
	return pdfMatrix{
		m[0]*n[0] + m[1]*n[2], m[0]*n[1] + m[1]*n[3],
		m[2]*n[0] + m[3]*n[2], m[2]*n[1] + m[3]*n[3],
		m[4]*n[0] + m[5]*n[2] + n[4], m[4]*n[1] + m[5]*n[3] + n[5],
	}
}

func translate(x, y float64) pdfMatrix { return pdfMatrix{1, 0, 0, 1, x, y} }

func matrixOf(a []any) (pdfMatrix, bool) {
	var m pdfMatrix
	if len(a) < 6 {
		return m, false
	}
	for i, v := range a[len(a)-6:] {
		n, ok := numOf(v)
		if !ok {
			return m, false
		}
		m[i] = n
	}
	return m, true
}

// textState is the part of the graphics state the text needs.
type textState struct {
	ctm                  pdfMatrix
	tc, tw, th, tl, rise float64
	fs                   float64
	font                 *pdfFont
}

// maxPDFStates bounds the saved graphics states (q without Q).
const maxPDFStates = 64

// pageText reads the text of one page in the order its content stream shows it, a new line where the baseline moves and a
// space where a gap stands between two pieces of one line.
type pageText struct {
	d        *pdfDoc
	b        strings.Builder
	images   bool
	unmapped int
	started  bool
	lastX    float64
	lastY    float64
	lastSize float64
	drawing  map[*pdfStream]bool
	draws    int
	// broken is set when a content stream or a form of the page did not decode or parse to its end.
	broken bool
}

// pdfContent keeps the decoded stream. After a complete reading, operands that had no following
// operator can be counted without parsing them again. Every draw still executes all operators.
type pdfContent struct {
	data       []byte
	tailStart  int
	tailTokens int
}

func (d *pdfDoc) countTokens(n int) bool {
	d.work += n
	if d.work > maxPDFWork {
		d.fail(fmt.Errorf("%w: reading the text of the file takes too long", ErrTooLarge))
		return false
	}
	return true
}

func (t *pageText) run(content *pdfContent, res pdfDict, ctm pdfMatrix, depth int) error {
	d := t.d
	gs := textState{ctm: ctm, th: 1}
	var saved []textState
	tm, tlm := identityMatrix, identityMatrix
	l := &pdfLexer{b: content.data}
	lastOpEnd, operands := 0, 0
	ops := make([]any, 0, 16)
	nums := func(n int) ([]float64, bool) {
		if len(ops) < n {
			return nil, false
		}
		out := make([]float64, n)
		for i, v := range ops[len(ops)-n:] {
			f, ok := numOf(v)
			if !ok {
				return nil, false
			}
			out[i] = f
		}
		return out, true
	}
	lastOf := func() any {
		if len(ops) == 0 {
			return nil
		}
		return ops[len(ops)-1]
	}
	nextLine := func() {
		tlm = translate(0, -gs.tl).mul(tlm)
		tm = tlm
	}
	for d.err == nil {
		if content.tailTokens > 0 && l.pos == content.tailStart {
			d.countTokens(content.tailTokens)
			break
		}
		v, err := l.next(0)
		if err != nil {
			if errors.Is(err, io.EOF) {
				content.tailStart, content.tailTokens = lastOpEnd, operands
			} else {
				t.broken = true // a broken stream: what it showed stays, and the page says its text is not whole
			}
			break
		}
		if !d.countTokens(1) {
			break
		}
		op, isOp := v.(pdfKeyword)
		if !isOp {
			operands++
			if len(ops) >= 64 {
				ops = append(ops[:0], ops[len(ops)-8:]...)
			}
			ops = append(ops, v)
			continue
		}
		switch op {
		case "BI":
			t.images = true
			l.skipInlineImage()
		case "q":
			if len(saved) < maxPDFStates {
				saved = append(saved, gs)
			}
		case "Q":
			if n := len(saved); n > 0 {
				gs, saved = saved[n-1], saved[:n-1]
			}
		case "cm":
			if m, ok := matrixOf(ops); ok {
				gs.ctm = m.mul(gs.ctm)
			}
		case "BT":
			tm, tlm = identityMatrix, identityMatrix
		case "Tc", "Tw", "Tz", "TL", "Ts":
			if n, ok := nums(1); ok {
				switch op {
				case "Tc":
					gs.tc = n[0]
				case "Tw":
					gs.tw = n[0]
				case "Tz":
					gs.th = n[0] / 100
				case "TL":
					gs.tl = n[0]
				default:
					gs.rise = n[0]
				}
			}
		case "Tf":
			if len(ops) >= 2 {
				if n, ok := numOf(ops[len(ops)-1]); ok {
					gs.fs = n
				}
				gs.font = t.font(res, nameOf(ops[len(ops)-2]))
			}
		case "Td", "TD":
			if n, ok := nums(2); ok {
				if op == "TD" {
					gs.tl = -n[1]
				}
				tlm = translate(n[0], n[1]).mul(tlm)
				tm = tlm
			}
		case "Tm":
			if m, ok := matrixOf(ops); ok {
				tm, tlm = m, m
			}
		case "T*":
			nextLine()
		case "Tj", "'":
			if op == "'" {
				nextLine()
			}
			if s, ok := lastOf().(pdfString); ok {
				t.show(s, &gs, &tm)
			}
		case "\"":
			if n, ok := numsBefore(ops); ok {
				gs.tw, gs.tc = n[0], n[1]
			}
			nextLine()
			if s, ok := lastOf().(pdfString); ok {
				t.show(s, &gs, &tm)
			}
		case "TJ":
			if arr, ok := lastOf().(pdfArray); ok {
				for _, x := range arr {
					switch e := x.(type) {
					case pdfString:
						t.show(e, &gs, &tm)
					case int, float64:
						n, _ := numOf(e)
						tm = translate(-n/1000*gs.fs*gs.th, 0).mul(tm)
					}
				}
			}
		case "Do":
			t.draw(res, nameOf(lastOf()), gs.ctm, depth)
		}
		lastOpEnd, operands = l.pos, 0
		ops = ops[:0]
	}
	return d.err
}

// numsBefore reads the two numbers before the string of the operator ".
func numsBefore(ops []any) ([2]float64, bool) {
	var out [2]float64
	if len(ops) < 3 {
		return out, false
	}
	a, ok1 := numOf(ops[len(ops)-3])
	b, ok2 := numOf(ops[len(ops)-2])
	out[0], out[1] = a, b
	return out, ok1 && ok2
}

func (t *pageText) font(res pdfDict, name pdfName) *pdfFont {
	fonts := dictOf(t.d.resolve(res["Font"]))
	v, ok := fonts[name]
	if !ok {
		return nil
	}
	return t.d.font(v)
}

// draw draws an XObject: an image marks the page, a form is read as a part of the page.
func (t *pageText) draw(res pdfDict, name pdfName, ctm pdfMatrix, depth int) {
	d := t.d
	s, ok := d.resolve(dictOf(d.resolve(res["XObject"]))[name]).(*pdfStream)
	if !ok {
		return
	}
	switch nameOf(d.resolve(s.dict["Subtype"])) {
	case "Image":
		t.images = true
	case "Form":
		if depth >= maxPDFFormDepth || t.drawing[s] || t.draws >= maxPDFDraws {
			return
		}
		t.draws++
		form, ok := d.forms[s]
		if !ok {
			if data, err := d.decode(s); err == nil && data != nil {
				form = &pdfContent{data: data}
			}
			d.forms[s] = form // a form that does not decode is remembered as such: nil
		}
		if form == nil {
			t.broken = true
			return
		}
		fres := dictOf(d.resolve(s.dict["Resources"]))
		if fres == nil {
			fres = res
		}
		m := identityMatrix
		if arr, ok := d.resolve(s.dict["Matrix"]).(pdfArray); ok {
			if fm, ok := matrixOf(arr); ok {
				m = fm
			}
		}
		t.drawing[s] = true
		_ = t.run(form, fres, m.mul(ctm), depth+1)
		delete(t.drawing, s)
	}
}

// show shows a string in the current font and moves the text matrix past it.
func (t *pageText) show(s pdfString, gs *textState, tm *pdfMatrix) {
	d := t.d
	d.work += len(s)
	f := gs.font
	if f == nil {
		f = d.plainFont()
	}
	scale := pdfMatrix{gs.fs * gs.th, 0, 0, gs.fs, 0, gs.rise}
	start := scale.mul(*tm).mul(gs.ctm)
	size := math.Hypot(start[2], start[3])
	if size < 1 || math.IsNaN(size) || math.IsInf(size, 0) {
		size = 1
	}
	shown := false
	f.each(s, func(c pdfCode) {
		r, ok := f.text(c)
		switch {
		case !ok:
			t.unmapped++
		case r != "" && d.err == nil:
			// Each piece is written into the page as it comes, within the bound of the text: a code that maps to several
			// characters, shown millions of times, never grows a buffer past it.
			if !shown {
				t.place(r, start, size, f.known)
				shown = true
			}
			t.write(r)
		}
		adv := f.width(c)/1000*gs.fs + gs.tc
		if c.n == 1 && c.v == ' ' {
			adv += gs.tw
		}
		*tm = translate(adv*gs.th, 0).mul(*tm)
	})
	if shown {
		end := scale.mul(*tm).mul(gs.ctm)
		t.lastX, t.lastY, t.lastSize, t.started = end[4], end[5], size, true
	}
}

// write adds text to the page within the bound of the text of the file; past it the reading ends with ErrTooLarge.
func (t *pageText) write(s string) {
	if t.d.text+len(s) > t.d.textLimit {
		t.d.fail(fmt.Errorf("%w: the text of the file is more than %d bytes", ErrTooLarge, t.d.textLimit))
		return
	}
	t.d.text += len(s)
	t.b.WriteString(s)
}

// place starts a piece of text whose first characters are first at the origin of start (device space): a new line where
// the baseline moved, a space where a gap stands on the same line.
func (t *pageText) place(first string, start pdfMatrix, size float64, known bool) {
	if t.started {
		ref := math.Max(size, t.lastSize)
		if math.Abs(start[5]-t.lastY) > ref/2 {
			t.newline()
		} else {
			gap, limit := start[4]-t.lastX, 0.15*ref
			if !known {
				limit = 0.3 * ref
			}
			out := t.b.String()
			if (gap > limit || gap < -1.5*ref) && out != "" && !strings.HasSuffix(out, " ") && !strings.HasSuffix(out, "\n") && !strings.HasPrefix(first, " ") {
				t.write(" ")
			}
		}
	}
}

func (t *pageText) newline() {
	if n := t.b.Len(); n > 0 && !strings.HasSuffix(t.b.String(), "\n") {
		t.write("\n")
	}
}

var pdfLigatures = strings.NewReplacer("\ufb00", "ff", "\ufb01", "fi", "\ufb02", "fl", "\ufb03", "ffi", "\ufb04", "ffl", "\u00ad", "") //nolint:gochecknoglobals // a fixed replacer, safe for concurrent use

// finish is the text of the page: lines without spaces at their ends, ligatures as letters, no control characters.
func (t *pageText) finish() string {
	lines := strings.Split(t.b.String(), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(strings.Map(func(r rune) rune {
			switch {
			case r == '\t':
				return ' '
			case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
				return -1
			}
			return r
		}, pdfLigatures.Replace(line)), " ")
	}
	return strings.Trim(strings.Join(lines, "\n"), "\n ")
}
