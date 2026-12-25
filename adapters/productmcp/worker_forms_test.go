package productmcp

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// formsOf is the redaction forms of a server with one secret header.
func formsOf(value string) []string {
	return redactionForms([]upstreamHeader{{name: "X-Api-Key", value: value}})
}

// wantMasked requires that text is changed and holds no part of a secret form.
func wantMasked(t *testing.T, name, text string, forms []string, leaked ...string) {
	t.Helper()
	got := redactString(text, forms)
	if got == text || !strings.Contains(got, redactedMark) {
		t.Fatalf("%s: not masked: %q", name, got)
	}
	for _, l := range leaked {
		if strings.Contains(got, l) {
			t.Fatalf("%s: %q still in %q", name, l, got)
		}
	}
}

func TestRedactionFormsKeepPlainSecretsFirstClass(t *testing.T) {
	forms := redactionForms([]upstreamHeader{{name: "X-Token", value: "Bearer " + testSecret}})
	for _, want := range []string{"Bearer " + testSecret, testSecret} {
		found := false
		for _, f := range forms {
			found = found || f == want
		}
		if !found {
			t.Fatalf("form %q missing", want)
		}
	}
	for i := 1; i < len(forms); i++ {
		if len(forms[i]) > len(forms[i-1]) {
			t.Fatalf("forms are not longest first: %q before %q", forms[i-1], forms[i])
		}
	}
}

func TestHexEchoOfSecretIsMasked(t *testing.T) {
	forms := formsOf(testSecret)
	h := hex.EncodeToString([]byte(testSecret))
	wantMasked(t, "lower", "key="+h+"!", forms, h)
	wantMasked(t, "upper", "key="+strings.ToUpper(h)+"!", forms, strings.ToUpper(h))
}

func TestBase64EchoOfSecretIsMasked(t *testing.T) {
	const secret = "??>>~~key-xyz-1234" // standard base64 of it holds '+' and '/', the URL form '-' and '_'
	forms := formsOf(secret)
	for name, enc := range map[string]*base64.Encoding{
		"std": base64.StdEncoding, "std raw": base64.RawStdEncoding, "url": base64.URLEncoding, "url raw": base64.RawURLEncoding,
	} {
		text := enc.EncodeToString([]byte(secret))
		wantMasked(t, name, "token: "+text+" end", forms, text)
	}
	if std := base64.StdEncoding.EncodeToString([]byte(secret)); !strings.ContainsAny(std, "+/") {
		t.Fatalf("fixture does not exercise the alphabets: %s", std)
	}
}

// TestBase64EchoInsideLongerTextIsMasked has the secret in a longer base64 text at each of the three offsets, as in an
// HTTP Basic credential, followed by more data.
func TestBase64EchoInsideLongerTextIsMasked(t *testing.T) {
	const secret = "sk-test-secret-value-42"
	forms := formsOf(secret)
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.RawURLEncoding} {
		for k := range 3 {
			for _, tail := range []string{"", "x", "xy", "xyz:more data after the secret"} {
				text := enc.EncodeToString([]byte(strings.Repeat("u", k) + secret + tail))
				got := redactString(text, forms)
				leftover := len(strings.ReplaceAll(got, redactedMark, ""))
				// What remains is at most the characters shared with the neighbours.
				if !strings.Contains(got, redactedMark) || leftover > len(text)-(len(secret)*4/3-4) {
					t.Fatalf("offset %d tail %q: %q -> %q", k, tail, text, got)
				}
			}
		}
	}
}

func TestPercentEncodedEchoOfSecretIsMasked(t *testing.T) {
	const secret = "p@ss/w:rd+x y=1&z"
	forms := formsOf(secret)
	var all strings.Builder
	for i := range len(secret) {
		fmt.Fprintf(&all, "%%%02X", secret[i])
	}
	for name, text := range map[string]string{
		"query":        url.QueryEscape(secret),
		"query lower":  strings.ToLower(url.QueryEscape(secret)),
		"path":         url.PathEscape(secret),
		"every byte":   all.String(),
		"every lower":  strings.ToLower(all.String()),
		"inside a url": "https://h/x?k=" + url.QueryEscape(secret) + "&a=b",
	} {
		wantMasked(t, name, text, forms, text[strings.IndexAny(text, "%@")+1:])
	}
}

// TestJSONEscapedEchoOfSecretIsMasked puts the secret in a text that is itself JSON, where it is escaped.
func TestJSONEscapedEchoOfSecretIsMasked(t *testing.T) {
	const secret = `ab"cd\ef/<gh>&ij-kl`
	forms := formsOf(secret)
	inner, err := json.Marshal(map[string]string{"k": secret})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(inner), `\"`) || !strings.Contains(string(inner), "\\u003c") {
		t.Fatalf("fixture does not exercise the escapes: %s", inner)
	}
	var unicode strings.Builder
	for i := range len(secret) {
		fmt.Fprintf(&unicode, `\u%04x`, secret[i])
	}
	for name, text := range map[string]string{
		"encoder":        string(inner),
		"no html escape": `{"k":"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(secret) + `"}`,
		"slash escaped":  `{"k":"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "/", `\/`).Replace(secret) + `"}`,
		"unicode":        `{"k":"` + unicode.String() + `"}`,
		"unicode upper":  `{"k":"` + strings.ReplaceAll(strings.ToUpper(unicode.String()), `\U`, `\u`) + `"}`,
	} {
		got := redactString(text, forms)
		if got == text || !strings.Contains(got, redactedMark) || strings.Contains(got, `\u00`) || strings.Contains(got, "ef") {
			t.Fatalf("%s: %q -> %q", name, text, got)
		}
	}
	// The redaction of the whole answer decodes the outer JSON first, so the escape of the outer layer is no obstacle.
	res := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(inner)}}}
	clean, err := redactResult(context.Background(), res, forms)
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(clean); strings.Contains(string(raw), "ef") || !strings.Contains(string(raw), redactedMark) {
		t.Fatalf("nested JSON echo: %s", raw)
	}
}

func TestSecretSplitBetweenContentPartsIsMasked(t *testing.T) {
	forms := formsOf(testSecret)
	cut := len(testSecret) / 2
	res := &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: "key=" + testSecret[:cut]},
		&mcp.TextContent{Text: testSecret[cut:] + " done"},
	}}
	clean, err := redactResult(context.Background(), res, forms)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(clean)
	for _, part := range []string{testSecret[:cut], testSecret[cut:]} {
		if strings.Contains(string(raw), part) {
			t.Fatalf("a part of the secret reached the CLI: %s", raw)
		}
	}
	if strings.Count(string(raw), redactedMark) != 2 || !strings.Contains(string(raw), "key=") || !strings.Contains(string(raw), " done") {
		t.Fatalf("unexpected answer: %s", raw)
	}
}

func TestSecretSplitBetweenFieldsAndElementsIsMasked(t *testing.T) {
	forms := formsOf(testSecret)
	chunks := []any{}
	for i := 0; i < len(testSecret); i += 5 {
		chunks = append(chunks, testSecret[i:min(i+5, len(testSecret))])
	}
	original := append([]any(nil), chunks...)
	v := map[string]any{"a": chunks, "b": "left alone", "c": map[string]any{"d": "x"}}
	got, _ := json.Marshal(redactTree(v, forms))
	for _, c := range original {
		if strings.Contains(string(got), c.(string)) {
			t.Fatalf("chunk %q survived: %s", c, got)
		}
	}
	if !strings.Contains(string(got), "left alone") || !strings.Contains(string(got), `"d":"x"`) {
		t.Fatalf("unrelated values changed: %s", got)
	}
	// Two neighbouring fields, in key order.
	v2 := map[string]any{"p1": testSecret[:9], "p2": testSecret[9:]}
	if got, _ := json.Marshal(redactTree(v2, forms)); strings.Contains(string(got), testSecret[:9]) || strings.Contains(string(got), testSecret[9:]) {
		t.Fatalf("fields: %s", got)
	}
}

// TestShortValuesAreNotMaskedByFragments is the boundary: a short secret is masked as it is, but its encodings and its
// halves are not searched, because they would match ordinary text.
func TestShortValuesAreNotMaskedByFragments(t *testing.T) {
	const secret = "ab12!"
	forms := formsOf(secret)
	if len(forms) != 1 || forms[0] != secret {
		t.Fatalf("a short secret got forms %v", forms)
	}
	for _, text := range []string{hex.EncodeToString([]byte(secret)), base64.StdEncoding.EncodeToString([]byte(secret)), url.QueryEscape(secret)} {
		if got := redactString(text, forms); got != text {
			t.Fatalf("%q was masked", text)
		}
	}
	if got := redactString("x ab12! y", forms); got != "x "+redactedMark+" y" {
		t.Fatalf("plain short secret: %q", got)
	}
	// Short secret split between two values: not joined.
	if got, _ := json.Marshal(redactTree([]any{"ab1", "2!"}, forms)); string(got) != `["ab1","2!"]` {
		t.Fatalf("short secret split: %s", got)
	}
	// An ordinary text is untouched by the forms of a long secret.
	long := formsOf(testSecret)
	for _, text := range []string{"The quick brown fox jumps over the lazy dog 1234567890", "sk-test", "secret-value", "value-42"} {
		if got := redactString(text, long); got != text {
			t.Fatalf("ordinary text %q masked: %q", text, got)
		}
	}
	// A two-part answer whose parts only look alike is not joined below minSplitSecret.
	if got, _ := json.Marshal(redactTree([]any{"xx" + testSecret[:6], testSecret[6:10] + "yy"}, long)); strings.Contains(string(got), redactedMark) {
		t.Fatalf("short cross-value match masked: %s", got)
	}
}

func TestEncodedSecretAsObjectKeyWithholdsAnswer(t *testing.T) {
	forms := formsOf(testSecret)
	res := &mcp.CallToolResult{StructuredContent: map[string]any{hex.EncodeToString([]byte(testSecret)): "v"}}
	if _, err := redactResult(context.Background(), res, forms); !errors.Is(err, errAnswerWithheld) {
		t.Fatalf("encoded secret as a key: %v", err)
	}
}

// TestBinaryContentCarriesEncodedSecret masks the base64 form of the secret inside the bytes of an image part.
func TestBinaryContentCarriesEncodedSecret(t *testing.T) {
	forms := formsOf(testSecret)
	data := []byte("PNG..." + base64.StdEncoding.EncodeToString([]byte(testSecret)) + "...")
	res := &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{Data: data, MIMEType: "image/png"}}}
	_ = scrubContent(context.Background(), res.Content, forms)
	if got := res.Content[0].(*mcp.ImageContent).Data; strings.Contains(string(got), base64.StdEncoding.EncodeToString([]byte(testSecret))) {
		t.Fatalf("binary part kept the encoded secret: %q", got)
	}
}

// TestWorkerServerRedactsEncodedForms checks that a route of the listener masks with the encoded forms, not only the value.
func TestWorkerServerRedactsEncodedForms(t *testing.T) {
	up := newFakeUpstream(t, false, 0)
	ws, err := newWorkerServer(externalTo("docs", up.url, []string{"echo_read"}, true), true, workerTimeouts{}, make(chan struct{}, 1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ws.up.close)
	h := hex.EncodeToString([]byte(testSecret))
	if got := redactString("x"+h+"y", ws.secrets); got != "x"+redactedMark+"y" {
		t.Fatalf("the route does not mask the hex form: %q", got)
	}
}
