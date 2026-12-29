package redact

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

func TestVariableForms(t *testing.T) {
	const secret = "test ?/<&\"\ncomputer🧪+>"
	raw := []byte(secret)
	quoted, err := json.Marshal(secret)
	if err != nil {
		t.Fatal(err)
	}
	m := New(map[string]string{"SAMPLE": secret})
	forms := []string{secret, "computer🧪+>", string(quoted[1 : len(quoted)-1]), url.QueryEscape(secret), url.PathEscape(secret), strings.ReplaceAll(url.QueryEscape(secret), "+", "%20"), hex.EncodeToString(raw), strings.ToUpper(hex.EncodeToString(raw))}
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		forms = append(forms, encoding.EncodeToString(raw), encoding.EncodeToString([]byte(secret+"\n")))
	}
	for i, form := range forms {
		if !m.Contains([]byte(form)) || m.Text("SAMPLE="+form) != "SAMPLE="+mark {
			t.Errorf("form %d escaped matching", i)
		}
	}
	if m.Contains([]byte("SAMPLE")) || m.Text("SAMPLE") != "SAMPLE" {
		t.Fatal("name was hidden")
	}
}

func TestVariableOverlapAndWrap(t *testing.T) {
	m := New(map[string]string{"A": "abcdefghi", "B": "efghijklm", "C": "Bearer test_token"})
	if got := m.Text("abcdefghijklm test_token"); got != mark+" "+mark {
		t.Fatal("overlap exposed part of a value")
	}
	for _, s := range []string{"abc\r\ndefghi", "YWJj\nZGVmZ2hp"} {
		if !m.Contains([]byte(s)) || m.Text(s) != mark {
			t.Fatal("line wrap escaped masking")
		}
	}
	if m.Text(strings.Repeat("abcdefghi", 1<<17)) != mark {
		t.Fatal("match budget did not withhold the payload")
	}
}

func TestVariableWrappedOverlap(t *testing.T) {
	m := New(map[string]string{"A": "abcdefghi", "B": "efghijklm", "C": "line-one\nline-two"})
	for _, s := range []string{"abcdefghi\njklm", "abcd\nefghijklm", "efghijklm\nabcdefghi\r\njklm"} {
		if !m.Contains([]byte(s)) || m.Text(s) != mark {
			t.Fatal("overlapping wrapped value left a fragment")
		}
	}
	if got := m.Text("status\nabcdefghi\nline-one\nline-two\nend"); got != "status\n"+mark+"\n"+mark+"\nend" {
		t.Fatal("ordinary multiline output not preserved")
	}
}

func TestVariableEscapedForms(t *testing.T) {
	m := New(map[string]string{"A": "abc/XYZé😀"})
	for _, s := range []string{
		"%61%62%63%2F%58%59%5A%C3%A9%F0%9F%98%80",
		"%61%62%63%2f%58%59%5a%c3%a9%f0%9f%98%80",
		`abc\/XYZé😀`, `abc/XYZ\u00e9\ud83d\ude00`, `abc\/XYZ\u00E9\uD83D\uDE00`,
		`\u0061\u0062\u0063\u002f\u0058\u0059\u005a\u00e9\ud83d\ude00`,
	} {
		if !m.Contains([]byte(s)) || m.Text("ok "+s) != "ok "+mark {
			t.Fatal("escaped form not hidden")
		}
	}
}

func TestVariableJavaScriptComponent(t *testing.T) {
	m := New(map[string]string{"DEMO": "abc!de'f(g)*? /"})
	if got := m.Text("abc!de'f(g)*%3F%20%2F"); got != mark {
		t.Fatal("unmasked URL component")
	}
}
