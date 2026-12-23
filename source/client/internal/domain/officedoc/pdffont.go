package officedoc

import (
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/unicode/norm"
)

// pdfCode is one character code of a string a font shows: its value and its length in bytes.
type pdfCode struct {
	v uint32
	n int
}

// codeRange is a range of the codes of one length a CMap declares.
type codeRange struct {
	n      int
	lo, hi uint32
}

// pdfFont is what the reader needs of a font: how its strings split into codes, the text of a code and its width.
type pdfFont struct {
	multi  bool // a composite (Type0) font: codes of one to four bytes
	space  []codeRange
	minLen int
	uni    *toUnicode
	enc    *[256]string
	ucs2   bool // a composite font whose CMap is UCS-2 or UTF-16 (Uni…-UCS2-H): a code is the character
	widths map[uint32]float64
	dw     float64
	scale  float64
	known  bool // the widths are the font's own, not an estimate
}

// twoBytes is the code space of Identity-H and of the UCS-2 CMaps: two bytes a code.
func twoBytes() []codeRange { return []codeRange{{n: 2, lo: 0, hi: 0xFFFF}} }

// each calls fn for every code of s.
func (f *pdfFont) each(s []byte, fn func(pdfCode)) {
	if !f.multi {
		for _, b := range s {
			fn(pdfCode{v: uint32(b), n: 1})
		}
		return
	}
	for i := 0; i < len(s); {
		n := f.codeLen(s[i:])
		var v uint32
		for _, b := range s[i : i+n] {
			v = v<<8 | uint32(b)
		}
		fn(pdfCode{v: v, n: n})
		i += n
	}
}

func (f *pdfFont) codeLen(s []byte) int {
	var v uint32
	for n := 1; n <= 4 && n <= len(s); n++ {
		v = v<<8 | uint32(s[n-1])
		for _, r := range f.space {
			if r.n == n && v >= r.lo && v <= r.hi {
				return n
			}
		}
	}
	return min(max(f.minLen, 1), len(s))
}

// text is the text of a code: by the ToUnicode map, else by the encoding of a simple font or the UCS-2 CMap.
func (f *pdfFont) text(c pdfCode) (string, bool) {
	if f.uni != nil {
		if s, ok := f.uni.lookup(c); ok {
			return s, true
		}
	}
	switch {
	case f.multi && f.ucs2:
		if r := rune(c.v); r > 0 && utf8.ValidRune(r) { //nolint:gosec // a code is at most four bytes
			return string(r), true
		}
	case f.multi:
	case f.enc != nil && c.v < 256:
		if s := f.enc[c.v]; s != "" {
			return s, true
		}
	}
	return "", false
}

func (f *pdfFont) width(c pdfCode) float64 {
	if w, ok := f.widths[c.v]; ok {
		return w * f.scale
	}
	return f.dw * f.scale
}

// plainFont is the font of text shown with no font set: the standard encoding, widths estimated.
func (d *pdfDoc) plainFont() *pdfFont {
	if d.plain == nil {
		enc := pdfEncodingTables().standard
		d.plain = &pdfFont{enc: &enc, dw: 500, scale: 1}
	}
	return d.plain
}

// font is the font a resource names, read once per object.
func (d *pdfDoc) font(v any) *pdfFont {
	ref, isRef := v.(pdfRef)
	if isRef {
		if f, ok := d.fonts[ref]; ok {
			return f
		}
	}
	f := d.buildFont(dictOf(d.resolve(v)))
	if isRef {
		d.fonts[ref] = f
	}
	return f
}

func (d *pdfDoc) cmap(s *pdfStream) *toUnicode {
	if u, ok := d.cmaps[s]; ok {
		return u
	}
	var u *toUnicode
	if data, err := d.decode(s); err == nil {
		u = parseCMap(data)
	}
	d.cmaps[s] = u
	return u
}

func (d *pdfDoc) buildFont(fd pdfDict) *pdfFont {
	if fd == nil {
		return d.plainFont()
	}
	f := &pdfFont{scale: 1}
	if s, ok := d.resolve(fd["ToUnicode"]).(*pdfStream); ok {
		f.uni = d.cmap(s)
	}
	sub := nameOf(d.resolve(fd["Subtype"]))
	if sub == "Type0" {
		f.multi, f.dw, f.known = true, 1000, true
		switch e := d.resolve(fd["Encoding"]).(type) {
		case pdfName:
			name := string(e)
			f.ucs2 = strings.HasPrefix(name, "Uni") && (strings.Contains(name, "UCS2") || strings.Contains(name, "UTF16"))
			if name == "Identity-H" || name == "Identity-V" || f.ucs2 {
				f.space = twoBytes()
			}
		case *pdfStream:
			if u := d.cmap(e); u != nil {
				f.space = u.space
			}
		}
		if len(f.space) == 0 && f.uni != nil {
			f.space = f.uni.space
		}
		if len(f.space) == 0 {
			f.space = twoBytes()
		}
		f.minLen = 4
		for _, r := range f.space {
			f.minLen = min(f.minLen, r.n)
		}
		if desc, ok := d.resolve(fd["DescendantFonts"]).(pdfArray); ok && len(desc) > 0 {
			if df := dictOf(d.resolve(desc[0])); df != nil {
				if w, ok := numOf(d.resolve(df["DW"])); ok {
					f.dw = w
				}
				f.widths = d.cidWidths(d.resolve(df["W"]))
			}
		}
		return f
	}
	tables := pdfEncodingTables()
	base := &tables.standard
	if sub == "TrueType" {
		base = &tables.winAnsi
	}
	if bf := string(nameOf(d.resolve(fd["BaseFont"]))); strings.Contains(bf, "Symbol") || strings.Contains(bf, "Dingbats") {
		base = &tables.symbol
	}
	var diffs pdfArray
	switch e := d.resolve(fd["Encoding"]).(type) {
	case pdfName:
		if t := tables.named(e); t != nil {
			base = t
		}
	case pdfDict:
		if t := tables.named(nameOf(d.resolve(e["BaseEncoding"]))); t != nil {
			base = t
		}
		diffs, _ = d.resolve(e["Differences"]).(pdfArray)
	}
	enc := *base
	code := -1
	for _, x := range diffs {
		switch v := d.resolve(x).(type) {
		case int:
			code = v
		case float64:
			code = int(v)
		case pdfName:
			if code >= 0 && code < 256 {
				if s, ok := glyphText(string(v)); ok {
					enc[code] = s //nolint:gosec // 0 <= code < 256 is checked above
				}
			}
			code++
		}
	}
	f.enc = &enc
	f.widths = map[uint32]float64{}
	first, _ := d.intOf(fd["FirstChar"])
	ws, _ := d.resolve(fd["Widths"]).(pdfArray)
	for i, x := range ws {
		c := first + i
		if i >= 256 || c > 255 {
			break
		}
		if n, ok := numOf(d.resolve(x)); ok && c >= 0 {
			f.widths[uint32(c)] = n
		}
	}
	f.known = len(f.widths) > 0
	if desc := dictOf(d.resolve(fd["FontDescriptor"])); desc != nil {
		if mw, ok := numOf(d.resolve(desc["MissingWidth"])); ok {
			f.dw = mw
		}
	}
	if !f.known {
		f.dw = 500
	}
	if sub == "Type3" {
		if fm, ok := d.resolve(fd["FontMatrix"]).(pdfArray); ok && len(fm) > 0 {
			if a, ok := numOf(d.resolve(fm[0])); ok {
				f.scale = a * 1000
			}
		}
	}
	return f
}

// maxCIDWidths bounds the widths read from the W array of a composite font.
const maxCIDWidths = 1 << 16

func (d *pdfDoc) cidWidths(v any) map[uint32]float64 {
	arr, ok := v.(pdfArray)
	if !ok {
		return nil
	}
	w := map[uint32]float64{}
	for i := 0; i < len(arr) && len(w) < maxCIDWidths; {
		first, ok := d.intOf(arr[i])
		if !ok || first < 0 || i+1 >= len(arr) {
			break
		}
		if list, ok := d.resolve(arr[i+1]).(pdfArray); ok {
			for k, x := range list {
				if n, ok := numOf(d.resolve(x)); ok && len(w) < maxCIDWidths {
					w[uint32(first+k)] = n //nolint:gosec // first is within a billion
				}
			}
			i += 2
			continue
		}
		if i+2 >= len(arr) {
			break
		}
		last, ok1 := d.intOf(arr[i+1])
		n, ok2 := numOf(d.resolve(arr[i+2]))
		if !ok1 || !ok2 || last < first {
			break
		}
		for c := first; c <= last && len(w) < maxCIDWidths; c++ {
			w[uint32(c)] = n //nolint:gosec // c is within a billion
		}
		i += 3
	}
	return w
}

// pdfTables are the simple encodings of PDF, each code the text of its glyph.
type pdfTables struct {
	standard, winAnsi, macRoman, symbol [256]string
}

func (t *pdfTables) named(n pdfName) *[256]string {
	switch n {
	case "WinAnsiEncoding":
		return &t.winAnsi
	case "MacRomanEncoding":
		return &t.macRoman
	case "StandardEncoding":
		return &t.standard
	}
	return nil
}

var pdfEncodingTables = sync.OnceValue(func() *pdfTables { //nolint:gochecknoglobals // fixed tables of PDF, built once
	t := &pdfTables{}
	for c := 0x20; c < 0x7f; c++ {
		t.standard[c] = string(rune(c))
	}
	t.standard['\''], t.standard['`'] = "\u2019", "\u2018"
	for c, s := range standardUpper {
		t.standard[c] = s
	}
	fromCharmap := func(dst *[256]string, cm *charmap.Charmap) {
		for c := 0x20; c < 0x100; c++ {
			if r := cm.DecodeByte(byte(c)); r != utf8.RuneError && r >= 0x20 && (r < 0x7f || r > 0x9f) {
				dst[c] = string(r)
			}
		}
	}
	fromCharmap(&t.winAnsi, charmap.Windows1252)
	fromCharmap(&t.macRoman, charmap.Macintosh)
	t.winAnsi[0xA0], t.winAnsi[0xAD] = " ", "-"
	t.symbol[0x20], t.symbol[0xB7] = " ", "\u2022"
	return t
})

// standardUpper is the upper half of StandardEncoding.
var standardUpper = map[byte]string{ //nolint:gochecknoglobals // fixed table of PDF
	0xA1: "¡", 0xA2: "¢", 0xA3: "£", 0xA4: "⁄", 0xA5: "¥", 0xA6: "ƒ", 0xA7: "§", 0xA8: "¤", 0xA9: "'", 0xAA: "“", 0xAB: "«",
	0xAC: "‹", 0xAD: "›", 0xAE: "fi", 0xAF: "fl", 0xB1: "–", 0xB2: "†", 0xB3: "‡", 0xB4: "·", 0xB6: "¶", 0xB7: "•", 0xB8: "‚",
	0xB9: "„", 0xBA: "”", 0xBB: "»", 0xBC: "…", 0xBD: "‰", 0xBF: "¿", 0xC1: "`", 0xC2: "´", 0xC3: "ˆ", 0xC4: "˜", 0xC5: "¯",
	0xC6: "˘", 0xC7: "˙", 0xC8: "¨", 0xCA: "˚", 0xCB: "¸", 0xCD: "˝", 0xCE: "˛", 0xCF: "ˇ", 0xD0: "—", 0xE1: "Æ", 0xE3: "ª",
	0xE8: "Ł", 0xE9: "Ø", 0xEA: "Œ", 0xEB: "º", 0xF1: "æ", 0xF5: "ı", 0xF8: "ł", 0xF9: "ø", 0xFA: "œ", 0xFB: "ß",
}

// glyphNames are the glyph names of Differences that are not one letter, "uniXXXX", an accented letter or a Cyrillic afii name.
var glyphNames = map[string]string{ //nolint:gochecknoglobals // fixed table of the Adobe Glyph List
	"space": " ", "exclam": "!", "quotedbl": "\"", "numbersign": "#", "dollar": "$", "percent": "%", "ampersand": "&",
	"quotesingle": "'", "quoteright": "’", "parenleft": "(", "parenright": ")", "asterisk": "*", "plus": "+", "comma": ",",
	"hyphen": "-", "minus": "−", "period": ".", "slash": "/", "colon": ":", "semicolon": ";", "less": "<", "equal": "=",
	"greater": ">", "question": "?", "at": "@", "bracketleft": "[", "backslash": "\\", "bracketright": "]", "asciicircum": "^",
	"underscore": "_", "grave": "`", "quoteleft": "‘", "braceleft": "{", "bar": "|", "braceright": "}", "asciitilde": "~",
	"zero": "0", "one": "1", "two": "2", "three": "3", "four": "4", "five": "5", "six": "6", "seven": "7", "eight": "8", "nine": "9",
	"bullet": "•", "endash": "–", "emdash": "—", "ellipsis": "…", "quotedblleft": "“", "quotedblright": "”", "quotesinglbase": "‚",
	"quotedblbase": "„", "guillemotleft": "«", "guillemotright": "»", "guilsinglleft": "‹", "guilsinglright": "›", "dagger": "†",
	"daggerdbl": "‡", "perthousand": "‰", "trademark": "™", "copyright": "©", "registered": "®", "degree": "°", "section": "§",
	"paragraph": "¶", "periodcentered": "·", "Euro": "€", "sterling": "£", "yen": "¥", "cent": "¢", "currency": "¤", "florin": "ƒ",
	"brokenbar": "¦", "dieresis": "¨", "macron": "¯", "acute": "´", "cedilla": "¸", "ordfeminine": "ª", "ordmasculine": "º",
	"logicalnot": "¬", "plusminus": "±", "multiply": "×", "divide": "÷", "onehalf": "½", "onequarter": "¼", "threequarters": "¾",
	"onesuperior": "¹", "twosuperior": "²", "threesuperior": "³", "mu": "µ", "exclamdown": "¡", "questiondown": "¿",
	"nbspace": "\u00a0", "nonbreakingspace": "\u00a0", "sfthyphen": "-", "softhyphen": "-", "germandbls": "ß", "dotlessi": "ı",
	"AE": "Æ", "ae": "æ", "OE": "Œ", "oe": "œ", "Oslash": "Ø", "oslash": "ø", "Eth": "Ð", "eth": "ð", "Thorn": "Þ", "thorn": "þ",
	"Lslash": "Ł", "lslash": "ł", "fi": "fi", "fl": "fl", "ff": "ff", "ffi": "ffi", "ffl": "ffl", "circumflex": "ˆ", "tilde": "˜",
	"caron": "ˇ", "breve": "˘", "dotaccent": "˙", "ring": "˚", "ogonek": "˛", "hungarumlaut": "˝", "fraction": "⁄",
	"afii61352": "№", "numero": "№", "afii10051": "Ђ", "afii10052": "Ѓ", "afii10053": "Є", "afii10054": "Ѕ", "afii10055": "І",
	"afii10056": "Ї", "afii10057": "Ј", "afii10058": "Љ", "afii10059": "Њ", "afii10060": "Ћ", "afii10061": "Ќ", "afii10062": "Ў",
	"afii10099": "ђ", "afii10100": "ѓ", "afii10101": "є", "afii10102": "ѕ", "afii10103": "і", "afii10104": "ї", "afii10105": "ј",
	"afii10106": "љ", "afii10107": "њ", "afii10108": "ћ", "afii10109": "ќ", "afii10110": "ў", "afii10145": "Џ", "afii10193": "џ",
	"afii10050": "Ґ", "afii10098": "ґ",
}

// accents are the names of accents a glyph name joins to a letter (Aacute, ccaron).
var accents = map[string]string{ //nolint:gochecknoglobals // fixed table of the Adobe Glyph List
	"acute": "\u0301", "grave": "\u0300", "circumflex": "\u0302", "tilde": "\u0303", "dieresis": "\u0308", "ring": "\u030A",
	"cedilla": "\u0327", "caron": "\u030C", "breve": "\u0306", "macron": "\u0304", "ogonek": "\u0328", "dotaccent": "\u0307",
	"hungarumlaut": "\u030B", "commaaccent": "\u0326",
}

// glyphText is the text of a glyph name of the Adobe Glyph List as far as the reader knows it.
func glyphText(name string) (string, bool) {
	if name == "" || name[0] == '.' {
		return "", false
	}
	if i := strings.IndexByte(name, '.'); i > 0 {
		name = name[:i]
	}
	if strings.Contains(name, "_") {
		var b strings.Builder
		for part := range strings.SplitSeq(name, "_") {
			s, ok := glyphText(part)
			if !ok {
				return "", false
			}
			b.WriteString(s)
		}
		return b.String(), true
	}
	if s, ok := glyphNames[name]; ok {
		return s, true
	}
	if len(name) == 1 && ((name[0] >= 'A' && name[0] <= 'Z') || (name[0] >= 'a' && name[0] <= 'z')) {
		return name, true
	}
	if s, ok := afiiCyrillic(name); ok {
		return s, true
	}
	if s, ok := uniName(name); ok {
		return s, true
	}
	if len(name) > 1 && ((name[0] >= 'A' && name[0] <= 'Z') || (name[0] >= 'a' && name[0] <= 'z')) {
		if acc, ok := accents[name[1:]]; ok {
			return norm.NFC.String(name[:1] + acc), true
		}
	}
	return "", false
}

// afiiCyrillic reads the afii names of the Russian letters: afii10017–afii10049 capital, afii10065–afii10097 small, the letter Yo of both cases
// after the letter Ye.
func afiiCyrillic(name string) (string, bool) {
	var n int
	if !strings.HasPrefix(name, "afii") || len(name) != 9 {
		return "", false
	}
	for _, c := range name[4:] {
		if c < '0' || c > '9' {
			return "", false
		}
		n = n*10 + int(c-'0')
	}
	at := func(base rune, yo rune, k int) string {
		switch {
		case k < 6:
			return string(base + rune(k)) //nolint:gosec // 0 <= k < 33
		case k == 6:
			return string(yo)
		default:
			return string(base + rune(k-1)) //nolint:gosec // 0 <= k < 33
		}
	}
	switch {
	case n >= 10017 && n <= 10049:
		return at('А', 'Ё', n-10017), true
	case n >= 10065 && n <= 10097:
		return at('а', 'ё', n-10065), true
	}
	return "", false
}

// uniName reads "uniXXXX…" (groups of four hex digits) and "uXXXX" to "uXXXXXX".
func uniName(name string) (string, bool) {
	hexRunes := func(s string, size int) ([]rune, bool) {
		if s == "" || len(s)%size != 0 {
			return nil, false
		}
		var out []rune
		for i := 0; i < len(s); i += size {
			var v rune
			for _, c := range s[i : i+size] {
				if c > 0x7f || hexVal(byte(c)) < 0 { //nolint:gosec // c is ASCII when the byte is read
					return nil, false
				}
				v = v<<4 | rune(hexVal(byte(c))) //nolint:gosec // an ASCII hex digit, 0 to 15
			}
			if !utf8.ValidRune(v) {
				return nil, false
			}
			out = append(out, v)
		}
		return out, true
	}
	switch {
	case strings.HasPrefix(name, "uni"):
		if rs, ok := hexRunes(name[3:], 4); ok {
			return string(rs), true
		}
	case strings.HasPrefix(name, "u") && len(name) >= 5 && len(name) <= 7:
		if rs, ok := hexRunes(name[1:], len(name)-1); ok {
			return string(rs), true
		}
	}
	return "", false
}

// toUnicode is a ToUnicode CMap: the code space and the text of codes. A code is its value and its length in bytes: the
// one-byte <01> and the two-byte <0001> are different codes.
type toUnicode struct {
	space  []codeRange
	chars  map[uint64]string
	ranges [5][]uniRange // by the length of their codes, each sorted by lo
}

// uniRange is a bfrange: the text of its first code, the last unit counted up through the range, or one text per code.
type uniRange struct {
	lo, hi uint32
	base   []uint16
	list   []string
}

const (
	// maxCMapEntries bounds the entries read from one CMap.
	maxCMapEntries = 200_000
	// maxCMapTextBytes bounds the text one code of a CMap maps to: a ligature or a few letters, never a page.
	maxCMapTextBytes = 64
)

// cmapKey is the key of a code of n bytes (one to four) in the map of its text.
func cmapKey(n int, v uint32) uint64 { return uint64(n&7)<<32 | uint64(v) }

func codeOf(b []byte) uint32 {
	var v uint32
	for _, c := range b[max(0, len(b)-4):] {
		v = v<<8 | uint32(c)
	}
	return v
}

func utf16Units(b []byte) []uint16 {
	var u []uint16
	if len(b)%2 == 1 {
		u = append(u, uint16(b[0]))
		b = b[1:]
	}
	for i := 0; i+1 < len(b); i += 2 {
		u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
	}
	return u
}

func cmapText(v any) (string, bool) {
	switch t := v.(type) {
	case pdfString:
		return string(utf16.Decode(utf16Units(t[:min(len(t), maxCMapTextBytes)]))), true
	case pdfName:
		return glyphText(string(t))
	}
	return "", false
}

func parseCMap(data []byte) *toUnicode {
	u := &toUnicode{chars: map[uint64]string{}}
	l := &pdfLexer{b: data}
	var ops []any
	entries := 0
	for entries < maxCMapEntries {
		v, err := l.next(0)
		if err != nil {
			break
		}
		kw, ok := v.(pdfKeyword)
		if !ok {
			if len(ops) < 3*maxCMapEntries {
				ops = append(ops, v)
			}
			continue
		}
		switch kw {
		case "endcodespacerange":
			for i := 0; i+1 < len(ops); i += 2 {
				lo, ok1 := ops[i].(pdfString)
				hi, ok2 := ops[i+1].(pdfString)
				if ok1 && ok2 && len(lo) >= 1 && len(lo) <= 4 && len(hi) == len(lo) {
					u.space = append(u.space, codeRange{n: len(lo), lo: codeOf(lo), hi: codeOf(hi)})
					entries++
				}
			}
		case "endbfchar":
			for i := 0; i+1 < len(ops); i += 2 {
				src, ok := ops[i].(pdfString)
				if !ok || len(src) == 0 || len(src) > 4 {
					continue
				}
				if s, ok := cmapText(ops[i+1]); ok {
					u.chars[cmapKey(len(src), codeOf(src))] = s
					entries++
				}
			}
		case "endbfrange":
			for i := 0; i+2 < len(ops); i += 3 {
				lo, ok1 := ops[i].(pdfString)
				hi, ok2 := ops[i+1].(pdfString)
				if !ok1 || !ok2 || len(lo) == 0 || len(lo) > 4 || len(hi) != len(lo) {
					continue
				}
				r := uniRange{lo: codeOf(lo), hi: codeOf(hi)}
				if r.hi < r.lo {
					continue
				}
				switch dst := ops[i+2].(type) {
				case pdfString:
					if r.base = utf16Units(dst[:min(len(dst), maxCMapTextBytes)]); len(r.base) == 0 {
						continue
					}
				case pdfArray:
					for _, x := range dst {
						s, _ := cmapText(x)
						r.list = append(r.list, s)
					}
					entries += len(dst)
				default:
					continue
				}
				u.ranges[len(lo)] = append(u.ranges[len(lo)], r)
				entries++
			}
		}
		ops = ops[:0]
	}
	for _, rs := range u.ranges {
		sort.SliceStable(rs, func(i, j int) bool { return rs[i].lo < rs[j].lo })
	}
	return u
}

// lookup is the text of a code: by the entries of its own length, else, as readers forgive a map written with codes of
// another length than the font's, by an entry of the same value and another length.
func (u *toUnicode) lookup(c pdfCode) (string, bool) {
	if s, ok := u.find(c.n, c.v); ok {
		return s, true
	}
	for d := 1; d <= 3; d++ { // the nearest length first
		for _, n := range []int{c.n - d, c.n + d} {
			if s, ok := u.find(n, c.v); ok {
				return s, true
			}
		}
	}
	return "", false
}

// find is the text of the code v of n bytes: a bfchar, else the bfrange that holds it (the nearest few ranges below it).
func (u *toUnicode) find(n int, v uint32) (string, bool) {
	if n < 1 || n > 4 {
		return "", false
	}
	if s, ok := u.chars[cmapKey(n, v)]; ok {
		return s, true
	}
	ranges := u.ranges[n]
	i := sort.Search(len(ranges), func(i int) bool { return ranges[i].lo > v }) - 1
	for k := i; k >= 0 && k > i-4; k-- {
		r := ranges[k]
		if v < r.lo || v > r.hi {
			continue
		}
		off := v - r.lo
		if r.base == nil {
			if int64(off) < int64(len(r.list)) && r.list[off] != "" {
				return r.list[off], true
			}
			continue
		}
		units := slices.Clone(r.base)
		units[len(units)-1] += uint16(off) //nolint:gosec // the last unit counts up through the range, as the CMap says
		return string(utf16.Decode(units)), true
	}
	return "", false
}
