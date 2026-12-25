package officedoc

import (
	"errors"
	"fmt"
	"io"
	"strconv"
)

// The objects of a PDF file as the reader holds them: numbers are int or float64, true and false are bool, null is nil.
type (
	pdfName    string
	pdfKeyword string
	pdfString  []byte
	pdfArray   []any
	pdfDict    map[pdfName]any
	pdfRef     struct{ num, gen int }
	pdfStream  struct {
		dict pdfDict
		raw  []byte
	}
)

// pdfMaxDepth bounds arrays and dictionaries nested in one another.
const pdfMaxDepth = 64

// pdfMaxItems bounds the items of one array or dictionary.
const pdfMaxItems = 1 << 20

// errPDFSyntax is a broken object; it never leaves the package unwrapped.
var errPDFSyntax = errors.New("officedoc: broken PDF syntax")

// pdfLexer reads PDF objects from bytes. refs makes "n g R" a reference (in the body of a file, not in a content stream).
type pdfLexer struct {
	b    []byte
	pos  int
	refs bool
}

func isPDFSpace(c byte) bool {
	return c == 0 || c == '\t' || c == '\n' || c == '\f' || c == '\r' || c == ' '
}

func isPDFDelim(c byte) bool {
	switch c {
	case '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	}
	return false
}

func hexVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

// skip passes white space and comments.
func (l *pdfLexer) skip() {
	for l.pos < len(l.b) {
		c := l.b[l.pos]
		switch {
		case isPDFSpace(c):
			l.pos++
		case c == '%':
			for l.pos < len(l.b) && l.b[l.pos] != '\n' && l.b[l.pos] != '\r' {
				l.pos++
			}
		default:
			return
		}
	}
}

// next reads one object or keyword; io.EOF at the end of the bytes. A closing bracket comes back as a keyword.
func (l *pdfLexer) next(depth int) (any, error) {
	if depth > pdfMaxDepth {
		return nil, fmt.Errorf("%w: objects nested deeper than %d", errPDFSyntax, pdfMaxDepth)
	}
	l.skip()
	if l.pos >= len(l.b) {
		return nil, io.EOF
	}
	c := l.b[l.pos]
	switch {
	case c == '/':
		return l.name(), nil
	case c == '(':
		return l.literal(), nil
	case c == '<':
		if l.pos+1 < len(l.b) && l.b[l.pos+1] == '<' {
			l.pos += 2
			return l.dict(depth)
		}
		return l.hex(), nil
	case c == '[':
		l.pos++
		return l.array(depth)
	case c == '>':
		if l.pos+1 < len(l.b) && l.b[l.pos+1] == '>' {
			l.pos += 2
			return pdfKeyword(">>"), nil
		}
		l.pos++
		return pdfKeyword(">"), nil
	case c == ']' || c == ')' || c == '{' || c == '}':
		l.pos++
		return pdfKeyword(string(c)), nil
	case c == '+' || c == '-' || c == '.' || (c >= '0' && c <= '9'):
		return l.number(), nil
	}
	start := l.pos
	for l.pos < len(l.b) && !isPDFSpace(l.b[l.pos]) && !isPDFDelim(l.b[l.pos]) {
		l.pos++
	}
	switch word := string(l.b[start:l.pos]); word {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "null":
		return nil, nil
	default:
		return pdfKeyword(word), nil
	}
}

func (l *pdfLexer) name() pdfName {
	l.pos++
	var b []byte
	for l.pos < len(l.b) {
		c := l.b[l.pos]
		if isPDFSpace(c) || isPDFDelim(c) {
			break
		}
		if c == '#' && l.pos+2 < len(l.b) {
			if h, lo := hexVal(l.b[l.pos+1]), hexVal(l.b[l.pos+2]); h >= 0 && lo >= 0 {
				b = append(b, byte(h<<4|lo)) //nolint:gosec // two hex digits are a byte
				l.pos += 3
				continue
			}
		}
		b = append(b, c)
		l.pos++
	}
	return pdfName(b)
}

func (l *pdfLexer) number() any {
	start := l.pos
	for l.pos < len(l.b) {
		c := l.b[l.pos]
		if c != '+' && c != '-' && c != '.' && (c < '0' || c > '9') {
			break
		}
		l.pos++
	}
	s := string(l.b[start:l.pos])
	if n, err := strconv.Atoi(s); err == nil {
		if l.refs && n >= 0 {
			if ref, ok := l.ref(n); ok {
				return ref
			}
		}
		return n
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return f
	}
	return lenientFloat(s)
}

// lenientFloat reads a malformed number ("--5", "1.2.3") as its signs and leading digits, as readers commonly do.
func lenientFloat(s string) float64 {
	neg, i := false, 0
	for i < len(s) && (s[i] == '+' || s[i] == '-') {
		neg = neg != (s[i] == '-')
		i++
	}
	j, dot := i, false
	for j < len(s) && ((s[j] >= '0' && s[j] <= '9') || (s[j] == '.' && !dot)) {
		dot = dot || s[j] == '.'
		j++
	}
	f, err := strconv.ParseFloat(s[i:j], 64)
	if err != nil {
		return 0
	}
	if neg {
		return -f
	}
	return f
}

// ref reads " g R" after the number num; it leaves the position as it was when they do not follow.
func (l *pdfLexer) ref(num int) (pdfRef, bool) {
	save := l.pos
	l.skip()
	start := l.pos
	for l.pos < len(l.b) && l.b[l.pos] >= '0' && l.b[l.pos] <= '9' {
		l.pos++
	}
	if l.pos > start && l.pos-start < 7 {
		gen, _ := strconv.Atoi(string(l.b[start:l.pos]))
		l.skip()
		if l.pos < len(l.b) && l.b[l.pos] == 'R' && (l.pos+1 == len(l.b) || isPDFSpace(l.b[l.pos+1]) || isPDFDelim(l.b[l.pos+1])) {
			l.pos++
			return pdfRef{num: num, gen: gen}, true
		}
	}
	l.pos = save
	return pdfRef{}, false
}

// literal reads a string in parentheses; a string the bytes end inside ends with them.
func (l *pdfLexer) literal() pdfString {
	l.pos++
	var b []byte
	nest := 1
	for l.pos < len(l.b) {
		c := l.b[l.pos]
		l.pos++
		switch c {
		case '(':
			nest++
		case ')':
			nest--
			if nest == 0 {
				return b
			}
		case '\\':
			if l.pos >= len(l.b) {
				return b
			}
			e := l.b[l.pos]
			l.pos++
			switch e {
			case 'n':
				c = '\n'
			case 'r':
				c = '\r'
			case 't':
				c = '\t'
			case 'b':
				c = '\b'
			case 'f':
				c = '\f'
			case '\r':
				if l.pos < len(l.b) && l.b[l.pos] == '\n' {
					l.pos++
				}
				continue
			case '\n':
				continue
			default:
				c = e
				if e >= '0' && e <= '7' {
					v := int(e - '0')
					for k := 0; k < 2 && l.pos < len(l.b) && l.b[l.pos] >= '0' && l.b[l.pos] <= '7'; k++ {
						v = v*8 + int(l.b[l.pos]-'0')
						l.pos++
					}
					c = byte(v & 0xff)
				}
			}
		}
		b = append(b, c)
	}
	return b
}

// hex reads a string in angle brackets; a missing last digit is zero.
func (l *pdfLexer) hex() pdfString {
	l.pos++
	var b []byte
	hi := -1
	for l.pos < len(l.b) {
		c := l.b[l.pos]
		l.pos++
		if c == '>' {
			break
		}
		v := hexVal(c)
		if v < 0 {
			continue
		}
		if hi < 0 {
			hi = v
			continue
		}
		b = append(b, byte(hi<<4|v)) //nolint:gosec // two hex digits are a byte
		hi = -1
	}
	if hi >= 0 {
		b = append(b, byte(hi<<4)) //nolint:gosec // a hex digit shifted is a byte
	}
	return b
}

func (l *pdfLexer) array(depth int) (pdfArray, error) {
	var a pdfArray
	for {
		v, err := l.next(depth + 1)
		if errors.Is(err, io.EOF) {
			return a, nil
		}
		if err != nil {
			return nil, err
		}
		if k, ok := v.(pdfKeyword); ok && k == "]" {
			return a, nil
		}
		if len(a) >= pdfMaxItems {
			return nil, fmt.Errorf("%w: an array of more than %d items", errPDFSyntax, pdfMaxItems)
		}
		a = append(a, v)
	}
}

func (l *pdfLexer) dict(depth int) (pdfDict, error) {
	d := pdfDict{}
	for {
		k, err := l.next(depth + 1)
		if errors.Is(err, io.EOF) {
			return d, nil
		}
		if err != nil {
			return nil, err
		}
		key, isName := k.(pdfName)
		if !isName {
			if kw, ok := k.(pdfKeyword); ok && kw == ">>" {
				return d, nil
			}
			continue // a stray token among the keys is passed over
		}
		v, err := l.next(depth + 1)
		if errors.Is(err, io.EOF) {
			return d, nil
		}
		if err != nil {
			return nil, err
		}
		if kw, ok := v.(pdfKeyword); ok && kw == ">>" {
			return d, nil
		}
		if len(d) >= pdfMaxItems {
			return nil, fmt.Errorf("%w: a dictionary of more than %d keys", errPDFSyntax, pdfMaxItems)
		}
		d[key] = v
	}
}

// skipInlineImage passes the dictionary and the data of an inline image after BI, up to and with EI.
func (l *pdfLexer) skipInlineImage() {
	for {
		v, err := l.next(0)
		if err != nil {
			return
		}
		if kw, ok := v.(pdfKeyword); ok && kw == "ID" {
			break
		}
	}
	l.pos++ // the one white-space byte after ID
	for i := l.pos; i+1 < len(l.b); i++ {
		if l.b[i] == 'E' && l.b[i+1] == 'I' && i > 0 && isPDFSpace(l.b[i-1]) && (i+2 == len(l.b) || isPDFSpace(l.b[i+2]) || isPDFDelim(l.b[i+2])) {
			l.pos = i + 2
			return
		}
	}
	l.pos = len(l.b)
}

func numOf(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

func nameOf(v any) pdfName {
	n, _ := v.(pdfName)
	return n
}

func dictOf(v any) pdfDict {
	d, _ := v.(pdfDict)
	return d
}
