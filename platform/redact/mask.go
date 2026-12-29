// Package redact masks computer variables at the boundaries of a command and a turn.
package redact

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"unicode/utf16"
)

const (
	mark     = "[redacted]"
	maxSpans = 1 << 16
)

// Mask holds an immutable set of forms of the values. Its zero value hides nothing.
type Mask struct {
	forms   []string
	longest int
}

// New prepares a mask for the values alone. In particular a variable name is safe to show.
func New(values map[string]string) *Mask {
	forms := make(map[string]struct{})
	for _, value := range values {
		if value == "" {
			continue
		}
		addForms(forms, value)
		for line := range strings.SplitSeq(value, "\n") {
			if line = strings.TrimSpace(line); len(line) >= 8 && line != value {
				addForms(forms, line)
			}
		}
		if token, ok := strings.CutPrefix(value, "Bearer "); ok && token != "" {
			addForms(forms, token)
		}
	}
	m := &Mask{forms: make([]string, 0, len(forms))}
	for form := range forms {
		m.forms = append(m.forms, form)
		m.longest = max(m.longest, len(form))
	}
	return m
}

func addForms(forms map[string]struct{}, s string) {
	forms[s] = struct{}{}
	raw := []byte(s)
	h := hex.EncodeToString(raw)
	forms[h] = struct{}{}
	forms[strings.ToUpper(h)] = struct{}{}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		// A line-oriented tool may encode the trailing newline as well.
		for _, suffix := range []string{"", "\n", "\r\n"} {
			str := enc.EncodeToString([]byte(s + suffix))
			forms[str] = struct{}{}
			forms[strings.TrimRight(str, "=")] = struct{}{}
		}
	}
	var percent strings.Builder
	for i := 0; i < len(h); i += 2 {
		percent.WriteByte('%')
		percent.WriteString(h[i : i+2])
	}
	forms[percent.String()] = struct{}{}
	forms[strings.ToUpper(percent.String())] = struct{}{}
	component := strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
	// JavaScript encodeURIComponent preserves these five characters.
	js := strings.NewReplacer("%21", "!", "%27", "'", "%28", "(", "%29", ")", "%2A", "*").Replace(component)
	for _, escaped := range []string{url.QueryEscape(s), url.PathEscape(s), component, js} {
		forms[escaped] = struct{}{}
		lower := []byte(escaped)
		for i := 0; i+2 < len(lower); i++ {
			if lower[i] == '%' {
				copy(lower[i+1:], strings.ToLower(escaped[i+1:i+3]))
				i += 2
			}
		}
		forms[string(lower)] = struct{}{}
	}
	for _, html := range []bool{false, true} {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(html)
		if enc.Encode(s) == nil {
			body := b.String()[1 : b.Len()-2]
			addJSON(forms, body)
			if len(body) != len([]rune(body)) || strings.ContainsRune(body, 0x7f) {
				for _, digits := range []string{"0123456789abcdef", "0123456789ABCDEF"} {
					addJSON(forms, unicodeEscapes(body, digits, true))
				}
			}
		}
	}
	for _, digits := range []string{"0123456789abcdef", "0123456789ABCDEF"} {
		forms[unicodeEscapes(s, digits, false)] = struct{}{}
	}
}

func addJSON(forms map[string]struct{}, body string) {
	forms[body] = struct{}{}
	forms[strings.ReplaceAll(body, "/", `\/`)] = struct{}{}
}

// unicodeEscapes emits JSON UTF-16 escapes including surrogate pairs. For
// ASCII-only serializers, printable ASCII already escaped by JSON stays as is.
func unicodeEscapes(s, digits string, keepASCII bool) string {
	var out strings.Builder
	for _, unit := range utf16.Encode([]rune(s)) {
		if keepASCII && unit < 0x7f {
			out.WriteByte(byte(unit))
			continue
		}
		out.WriteString(`\u`)
		for _, shift := range []uint{12, 8, 4, 0} {
			out.WriteByte(digits[(unit>>shift)&15])
		}
	}
	return out.String()
}

// Contains reports whether raw includes any protected form, including line-wrapped output.
func (m *Mask) Contains(raw []byte) bool {
	if len(m.forms) == 0 {
		return false
	}
	return m.contains(raw) || bytes.ContainsAny(raw, "\r\n") && m.contains(withoutBreaks(raw)) ||
		scanTokens(raw, m.longest, m.contains, nil)
}

func (m *Mask) contains(raw []byte) bool {
	for _, form := range m.forms {
		if len(raw) >= len(form) && bytes.Contains(raw, []byte(form)) {
			return true
		}
	}
	return false
}

func withoutBreaks(raw []byte) []byte {
	out := make([]byte, 0, len(raw))
	for _, c := range raw {
		if c != '\r' && c != '\n' {
			out = append(out, c)
		}
	}
	return out
}

type span struct{ start, end int }

// Text masks all matches before a caller truncates text. Overlapping values are
// covered by one span, so replacing a shorter value cannot expose a longer one.
func (m *Mask) Text(text string) string {
	if len(m.forms) == 0 || text == "" {
		return text
	}
	var spans []span
	var flat string
	if strings.ContainsAny(text, "\r\n") {
		flat = string(withoutBreaks([]byte(text)))
	}
	for _, form := range m.forms {
		before := len(spans)
		for from := 0; from <= len(text)-len(form); {
			at := strings.Index(text[from:], form)
			if at < 0 {
				break
			}
			start := from + at
			spans = append(spans, span{start, start + len(form)})
			if len(spans) > maxSpans {
				return mark
			}
			from = start + 1
		}
		// Removing line breaks preserves every direct match of a single-line
		// form. Any additional match spans a break. Check before replacing even
		// one span, since a direct match can overlap a wrapped occurrence.
		if flat != "" && !strings.ContainsAny(form, "\r\n") && moreMatches(flat, form, len(spans)-before) {
			return mark
		}
	}
	if scanTokens([]byte(text), m.longest, m.contains, func(token span) bool {
		if token.end < len(text) && text[token.end-1] == '=' && text[token.end] == '=' {
			token.end++
		}
		spans = append(spans, token)
		return len(spans) > maxSpans
	}) {
		return mark
	}
	slices.SortFunc(spans, func(a, b span) int { return a.start - b.start })
	var b strings.Builder
	pos := 0
	for _, s := range spans {
		if s.start >= pos {
			b.WriteString(text[pos:s.start])
			b.WriteString(mark)
		}
		pos = max(pos, s.end)
	}
	if pos != 0 {
		b.WriteString(text[pos:])
		text = b.String()
	}
	return text
}

// moreMatches counts overlapping occurrences, stopping at the first excess.
func moreMatches(text, form string, allowed int) bool {
	for {
		at := strings.Index(text, form)
		if at < 0 {
			return false
		}
		if allowed == 0 {
			return true
		}
		allowed--
		text = text[at+1:]
	}
}
