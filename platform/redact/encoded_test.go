package redact

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
	"testing/iotest"
)

func TestEncodedCredentials(t *testing.T) {
	const value = "example??>>/🧪"
	values := map[string]string{"DEMO": value}
	mask := New(values)
	var index Index
	index.Add(values)
	index.Add(map[string]string{"DEMO": "rotated-value"})
	for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		for _, name := range []string{"", "a", "ab", "demo-user"} {
			token := encoding.EncodeToString([]byte(name + ":" + value))
			for _, credential := range []string{token, token[:5] + "\r\n" + token[5:]} {
				for _, prefix := range []string{"Authorization: Basic ", "token="} {
					text := prefix + credential + "; end"
					// A wrapped standalone form may also match inside the pair.
					masked := mask.Text(text)
					if masked != prefix+mark+"; end" && (masked != mark || !strings.Contains(credential, "\n")) {
						t.Fatal("credential was not fully masked")
					}
					if !mask.Contains([]byte(text)) || !index.Contains([]byte(text)) || !index.Unsafe(iotest.OneByteReader(strings.NewReader(text))) {
						t.Fatal("embedded credential escaped matching")
					}
				}
			}
		}
	}
	safe := "Basic " + base64.StdEncoding.EncodeToString([]byte("DEMO:other-value"))
	if mask.Text(safe) != safe || mask.Contains([]byte(safe)) || index.Contains([]byte(safe)) || index.Unsafe(strings.NewReader(safe)) {
		t.Fatal("unrelated credential was blocked")
	}
}

func TestEncodedCredentialWindowAndLogs(t *testing.T) {
	const value = "example-sample"
	values := map[string]string{"DEMO": value}
	var index Index
	index.Add(values)
	mask := New(values)
	window := newTokenScan(index.longest, index.contains, nil).window
	for _, offset := range []int{window*3/2 - 5, 65536*3/4 - 5} {
		token := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("a", offset) + ":" + value + ":tail"))
		if !index.Unsafe(strings.NewReader(token)) || !index.Contains([]byte(token)) || mask.Text(token) != mark {
			t.Fatal("credential crossed a window boundary")
		}
	}
	var out bytes.Buffer
	w := LogWriter{Out: &out, Index: &index}
	token := base64.StdEncoding.EncodeToString([]byte("test:" + value))
	for _, encoded := range []string{token, token[:5] + "\n" + token[5:]} {
		out.Reset()
		raw := []byte("one\n{\"msg\":\"Basic " + encoded + "\"}\ntwo\n")
		if n, err := w.Write(raw); err != nil || n != len(raw) || out.String() != "one\ntwo\n" {
			t.Fatal("log contained encoded credentials")
		}
	}
}

func TestEncodedCredentialInURLPath(t *testing.T) {
	const value = "example??>>/🧪"
	values := map[string]string{"DEMO": value}
	mask := New(values)
	var index Index
	index.Add(values)
	token := base64.RawURLEncoding.EncodeToString([]byte("name:" + value))
	for _, path := range []string{"/a/", "/ab/", "/abc/", "/abcd/"} {
		text := "request=" + path + token + "/detail?ok"
		if mask.Text(text) != "request="+mark+"?ok" || !mask.Contains([]byte(text)) || !index.Contains([]byte(text)) || !index.Unsafe(strings.NewReader(text)) {
			t.Fatal("URL path obscured an encoded credential")
		}
		var out bytes.Buffer
		w := LogWriter{Out: &out, Index: &index}
		if _, err := w.Write([]byte(text)); err != nil || out.Len() != 0 {
			t.Fatal("log contained a URL with encoded credentials")
		}
	}
}

func TestEncodedCredentialForms(t *testing.T) {
	values := map[string]string{"DEMO": "sample ?\"&/🧪"}
	mask := New(values)
	var index Index
	index.Add(values)
	for _, form := range mask.forms {
		pair := "name:" + form
		if strings.Contains(mask.Text(pair), form) || !index.Contains([]byte(pair)) {
			t.Fatal("a protected representation in a pair escaped the mask")
		}
		for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
			token := encoding.EncodeToString([]byte(pair))
			if mask.Text(token) != mark || !index.Contains([]byte(token)) || !index.Unsafe(strings.NewReader(token)) {
				t.Fatal("an encoded pair containing a protected representation escaped the mask")
			}
		}
	}
}
