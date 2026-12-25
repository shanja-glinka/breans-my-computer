package productmcp

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// Limits of the search for encoded and split secrets. A short value is searched only as it is: its encoded forms and its
// halves would match ordinary text.
const (
	// minEncodedSecret is the shortest secret (and header value) whose encoded forms are searched; base64 of 6 bytes is
	// 8 characters.
	minEncodedSecret = 6
	// minFragment is the shortest encoded form or base64 fragment that is searched. It is the number of characters that
	// stay the same when a secret of minEncodedSecret bytes sits at the worst offset (1 or 2 bytes into a base64 group)
	// inside a longer base64 text: 7 for 6 bytes, and more for a longer secret. A fragment of this length is as selective
	// as the plain secret of minEncodedSecret bytes that is searched anyway.
	minFragment = 7
	// minSplitSecret is the shortest match that is masked when it spans two string values of one answer.
	minSplitSecret = 12
)

// redactionForms returns everything searched for in an answer of an upstream server: the secret forms of its headers
// as they are, and, for a secret of at least minEncodedSecret bytes, the forms an upstream may return instead of the
// value itself:
//
//   - hex, lower and upper case;
//   - base64, standard and URL alphabet, padded and unpadded, and the fragments of it that stay the same when the value
//     sits at any of the three offsets inside a longer base64 text (for example in "user:secret");
//   - percent-encoding: the minimal forms of net/url, and every byte as %XX, in both cases of the hex digits;
//   - JSON string escaping, for a value inside a text that is itself JSON: the encoder's form with and without HTML
//     escaping, "\/" for "/", and every byte as \u00XX in both cases.
//
// A value split between two string values of one answer is not a form here; redactJSON finds it. The longest forms come
// first.
func redactionForms(headers []upstreamHeader) []string {
	base := secretForms(headers)
	seen := make(map[string]bool, 40*len(base))
	var forms []string
	add := func(s string, min int) {
		if len(s) >= min && !seen[s] {
			seen[s] = true
			forms = append(forms, s)
		}
	}
	for _, s := range base {
		add(s, 1)
	}
	for _, s := range base {
		if len(s) < minEncodedSecret {
			continue
		}
		for _, f := range encodedForms(s) {
			add(f, minFragment)
		}
	}
	sort.SliceStable(forms, func(i, j int) bool { return len(forms[i]) > len(forms[j]) })
	return forms
}

// encodedForms returns the encodings of s listed at redactionForms, without the value itself.
func encodedForms(s string) []string {
	var out []string
	out = append(out, hex.EncodeToString([]byte(s)), strings.ToUpper(hex.EncodeToString([]byte(s))))
	out = append(out, base64Forms(s)...)
	out = append(out, percentForms(s)...)
	out = append(out, jsonForms(s)...)
	return out
}

// base64Forms returns base64 of s in both alphabets. For each offset of s inside a longer text (0, 1 or 2 bytes before
// it) the characters that depend on the neighbours are cut: at the start, the first 0, 2 or 3 characters; at the end, the
// last one when the length leaves a partial group. The complete form of the value at the end of a text, padded and
// unpadded, is kept as well.
func base64Forms(s string) []string {
	var out []string
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
		for k, lead := range [3]int{0, 2, 3} {
			padded := enc.EncodeToString(append(make([]byte, k), s...))[lead:]
			full := strings.TrimRight(padded, "=")
			cut := full
			if (k+len(s))%3 != 0 {
				cut = full[:len(full)-1]
			}
			out = append(out, padded, full, cut)
		}
	}
	return out
}

// percentForms returns the percent-encodings of s that differ from s: the minimal forms of net/url, and all bytes as %XX,
// each with upper and lower case hex digits.
func percentForms(s string) []string {
	var out []string
	for _, minimal := range []string{url.QueryEscape(s), url.PathEscape(s)} {
		if minimal != s {
			out = append(out, minimal, lowerPercent(minimal))
		}
	}
	var upper, lower strings.Builder
	for i := 0; i < len(s); i++ {
		fmt.Fprintf(&upper, "%%%02X", s[i])
		fmt.Fprintf(&lower, "%%%02x", s[i])
	}
	return append(out, upper.String(), lower.String())
}

// lowerPercent lowers the hex digits of the escapes in a percent-encoded string.
func lowerPercent(s string) string {
	b := []byte(s)
	for i := 0; i+2 < len(b); i++ {
		if b[i] == '%' {
			b[i+1], b[i+2] = lowerHex(b[i+1]), lowerHex(b[i+2])
			i += 2
		}
	}
	return string(b)
}

func lowerHex(c byte) byte {
	if c >= 'A' && c <= 'F' {
		return c + 'a' - 'A'
	}
	return c
}

// jsonForms returns the forms of s inside a JSON string that differ from s.
func jsonForms(s string) []string {
	var out []string
	for _, escapeHTML := range []bool{true, false} {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(escapeHTML)
		if err := enc.Encode(s); err == nil {
			if inner := strings.TrimSuffix(buf.String(), "\n"); len(inner) >= 2 && inner[1:len(inner)-1] != s {
				out = append(out, inner[1:len(inner)-1])
			}
		}
	}
	for _, f := range append([]string{s}, out...) {
		if strings.Contains(f, "/") {
			out = append(out, strings.ReplaceAll(f, "/", `\/`))
		}
	}
	var upper, lower strings.Builder
	for i := 0; i < len(s); i++ {
		fmt.Fprintf(&upper, `\u%04X`, s[i])
		fmt.Fprintf(&lower, `\u%04x`, s[i])
	}
	return append(out, upper.String(), lower.String())
}
