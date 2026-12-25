package productmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// redactedMark replaces every occurrence of a resolved header value in an answer of an upstream server.
const redactedMark = "[redacted]"

// errAnswerWithheld refuses an upstream answer whose redaction would change its protocol structure. The caller turns it
// into a safe tool error, never into a renamed or re-flagged answer.
var errAnswerWithheld = errors.New("upstream answer withheld")

// errRedactionBudget refuses an upstream answer that holds more text, or more matches of a secret, than the redaction
// accepts to inspect. The answer is refused whole: an answer that cannot be inspected is not passed on unchecked.
var errRedactionBudget = errors.New("upstream answer exceeds the redaction budget")

// Bounds of the redaction of one answer. The work grows with the text and the matches, never with their product; these
// limits keep both within what a bounded upstream answer (workerMaxAnswerBytes) can hold.
const (
	// maxRedactText is the total length of the string values of one answer (or the bytes of one binary part) that is inspected.
	maxRedactText = 4 << 20
	// maxRedactSpans is the number of matches of all secret forms in one text.
	maxRedactSpans = 1 << 17
	// pollEvery is the number of loop steps between two looks at the context.
	pollEvery = 1 << 10
)

// responseEnvelope is the length of a JSON-RPC response around its id and its result: the fixed text only.
const responseEnvelope = len(`{"jsonrpc":"2.0","id":,"result":}`)

// requestIDKey carries the length of the id of the request being answered, as the SDK writes it.
type requestIDKey struct{}

// withRequestIDLen records in ctx the length of the id of the request being answered.
func withRequestIDLen(ctx context.Context, n int) context.Context {
	return context.WithValue(ctx, requestIDKey{}, n)
}

// wireIDOf returns the length of the id of a JSON-RPC request body as the SDK writes it into the answer. The id is taken from
// the SDK's own decoder, so a key the SDK does not read as "id" is not read here either. The SDK keeps the id as nil, a
// number or a string and encodes it without HTML escaping, and the escape of U+2028 or U+2029 makes an id longer than its
// inbound form. A body the SDK does not decode as a request, or whose id is not valid, reserves the largest id.
func wireIDOf(raw []byte) int {
	msg, err := jsonrpc.DecodeMessage(raw)
	if err != nil {
		return workerMaxInputBytes
	}
	req, ok := msg.(*jsonrpc.Request)
	if !ok || !req.ID.IsValid() {
		return workerMaxInputBytes
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(req.ID.Raw()); err != nil {
		return workerMaxInputBytes
	}
	return len(bytes.TrimRight(buf.Bytes(), "\n"))
}

// requestIDLen returns the length of the id of the request answered in ctx. A request without a recorded id reserves the
// largest id a request body may carry, so the bound holds for it as well.
func requestIDLen(ctx context.Context) int {
	if n, ok := ctx.Value(requestIDKey{}).(int); ok {
		return n
	}
	return workerMaxInputBytes
}

// fitsAnswer reports whether a result of n bytes, answered with an id of idLen bytes, stays within workerMaxAnswerBytes
// as the complete response the CLI receives.
func fitsAnswer(n, idLen int) bool {
	return n+responseEnvelope+idLen <= workerMaxAnswerBytes
}

// secretForms returns the values of a server's secret headers that must not reach the CLI: each value, and the token
// after a Bearer scheme when the value has one. The longest come first, so a longer value is replaced whole.
func secretForms(headers []upstreamHeader) []string {
	seen := make(map[string]bool, 2*len(headers))
	var forms []string
	add := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
			forms = append(forms, s)
		}
	}
	for _, h := range headers {
		add(h.value)
		add(strings.TrimPrefix(h.value, "Bearer "))
	}
	sort.SliceStable(forms, func(i, j int) bool { return len(forms[i]) > len(forms[j]) })
	return forms
}

// span is the range [from, to) of a string.
type span struct{ from, to int }

// findSpans returns the ranges of s that hold any of the forms, in order. Ranges that overlap are one range; ranges that
// only touch stay two. bounds are the start offsets of the string values s was joined from, ascending; a match that
// covers a bound spans two values and is kept only when it is at least minSplitSecret long. It stops with the error of
// ctx when ctx ends, and with errRedactionBudget when s holds more than maxRedactSpans matches.
func findSpans(ctx context.Context, s string, forms []string, bounds []int) ([]span, error) {
	var found []span
	steps := 0
	for _, f := range forms {
		if f == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for from := 0; from <= len(s)-len(f); {
			i := strings.Index(s[from:], f)
			if i < 0 {
				break
			}
			a := from + i
			from = a + 1
			steps++
			if steps%pollEvery == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			if len(f) < minSplitSecret && spansBound(a, a+len(f), bounds) {
				continue
			}
			if len(found) >= maxRedactSpans {
				return nil, errRedactionBudget
			}
			found = append(found, span{a, a + len(f)})
		}
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].from != found[j].from {
			return found[i].from < found[j].from
		}
		return found[i].to > found[j].to
	})
	return mergeSpans(found), nil
}

// mergeSpans joins the ranges of a list sorted by start that overlap; ranges that only touch stay two.
func mergeSpans(sorted []span) []span {
	var merged []span
	for _, sp := range sorted {
		if n := len(merged); n > 0 && sp.from < merged[n-1].to {
			merged[n-1].to = max(merged[n-1].to, sp.to)
			continue
		}
		merged = append(merged, sp)
	}
	return merged
}

// spansBound reports whether [from, to) covers the start of a string value other than the first.
func spansBound(from, to int, bounds []int) bool {
	i := sort.SearchInts(bounds, from+1)
	return i < len(bounds) && bounds[i] < to
}

// maskSpans returns s, which starts at offset start of the joined text, with every part covered by spans replaced by one
// redactedMark.
func maskSpans(s string, start int, spans []span) string {
	if s == "" {
		return s
	}
	end := start + len(s)
	var b strings.Builder
	pos := start
	for _, sp := range spans {
		if sp.to <= start || sp.from >= end {
			continue
		}
		from, to := max(sp.from, start), min(sp.to, end)
		b.WriteString(s[pos-start : from-start])
		b.WriteString(redactedMark)
		pos = to
	}
	b.WriteString(s[pos-start:])
	return b.String()
}

// redactText returns s with every occurrence of every secret replaced by redactedMark. The scan runs once over the
// input, so a mark is never rescanned. It fails with the error of ctx, or with errRedactionBudget for a text over the bounds.
func redactText(ctx context.Context, s string, secrets []string) (string, error) {
	if len(secrets) == 0 {
		return s, nil
	}
	if len(s) > maxRedactText {
		return "", errRedactionBudget
	}
	spans, err := findSpans(ctx, s, secrets, nil)
	if err != nil {
		return "", err
	}
	if len(spans) == 0 {
		return s, nil
	}
	return maskSpans(s, 0, spans), nil
}

// containsAny reports whether s holds any of the secrets.
func containsAny(s string, secrets []string) bool {
	for _, sec := range secrets {
		if sec != "" && strings.Contains(s, sec) {
			return true
		}
	}
	return false
}

// leaf is one string value of a decoded JSON value, the name of the object key it is under (of the array, for an element),
// and the way to replace it in place.
type leaf struct {
	text, key string
	set       func(string)
}

// collectLeaves appends the string values of v in document order: array elements in order, object members by key.
func collectLeaves(v any, key string, out []leaf) []leaf {
	switch t := v.(type) {
	case []any:
		for i := range t {
			if s, ok := t[i].(string); ok {
				out = append(out, leaf{s, key, func(x string) { t[i] = x }})
				continue
			}
			out = collectLeaves(t[i], key, out)
		}
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if s, ok := t[k].(string); ok {
				out = append(out, leaf{s, k, func(x string) { t[k] = x }})
				continue
			}
			out = collectLeaves(t[k], k, out)
		}
	}
	return out
}

// redactJSON replaces the secrets in the string values of a decoded JSON value, in place. Object keys are never changed:
// keys are protocol structure (isError, name, type, the shape of structuredContent), and a secret equal to one of them
// must not rename it. Values that are not strings keep their type.
//
// A secret an upstream split between several string values is masked in each of them, when the match is at least
// minSplitSecret long. Two orders of values are searched, each joined without a separator: all values in document order
// (array elements in order, object members by key), which finds neighbouring elements and fields; and, for each key
// name, the values under that name, which finds the parts of a content list whose other fields (type, annotations) lie
// between them. A secret split by anything else, or a short one, is not found.
//
// The work is linear: each order is joined once and searched once, and the ranges found in the joined text are laid out
// on the values by their offsets. A value set with more text than maxRedactText, or more matches than maxRedactSpans in
// one order, is refused with errRedactionBudget; ctx is looked at while searching.
func redactJSON(ctx context.Context, v any, secrets []string) (any, error) {
	if s, ok := v.(string); ok {
		return redactText(ctx, s, secrets)
	}
	if len(secrets) == 0 {
		return v, nil
	}
	leaves := collectLeaves(v, "", nil)
	total := 0
	all := make([]int, len(leaves))
	byKey := map[string][]int{}
	for i, l := range leaves {
		if total += len(l.text); total > maxRedactText {
			return nil, errRedactionBudget
		}
		all[i] = i
		byKey[l.key] = append(byKey[l.key], i)
	}
	masks := make([][]span, len(leaves))
	searchStream := func(stream []int) error {
		var joined strings.Builder
		bounds := make([]int, len(stream))
		for n, i := range stream {
			bounds[n] = joined.Len()
			joined.WriteString(leaves[i].text)
		}
		spans, err := findSpans(ctx, joined.String(), secrets, bounds)
		if err != nil {
			return err
		}
		layOut(spans, stream, bounds, leaves, masks)
		return nil
	}
	if err := searchStream(all); err != nil {
		return nil, err
	}
	for _, stream := range byKey {
		if len(stream) > 1 && len(stream) < len(all) {
			if err := searchStream(stream); err != nil {
				return nil, err
			}
		}
	}
	for i, l := range leaves {
		if len(masks[i]) == 0 {
			continue
		}
		sort.Slice(masks[i], func(a, b int) bool { return masks[i][a].from < masks[i][b].from })
		l.set(maskSpans(l.text, 0, mergeSpans(masks[i])))
	}
	return v, nil
}

// layOut adds to masks the part of each range of spans that lies in each value of a stream. spans are ascending and do
// not overlap, and bounds[n] is the offset of the value leaves[stream[n]] in the joined text, so one pass over both lists
// places every range: a range that covers several values is visited once for each of them, never once for every value.
func layOut(spans []span, stream, bounds []int, leaves []leaf, masks [][]span) {
	first := 0
	for n, i := range stream {
		lo, hi := bounds[n], bounds[n]+len(leaves[i].text)
		for first < len(spans) && spans[first].to <= lo {
			first++
		}
		for k := first; k < len(spans) && spans[k].from < hi; k++ {
			if from, to := max(spans[k].from, lo), min(spans[k].to, hi); from < to {
				masks[i] = append(masks[i], span{from - lo, to - lo})
			}
		}
	}
}

// decodeJSON decodes raw into a generic value. Numbers keep their text.
func decodeJSON(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

// secretKeyIn reports whether an object key anywhere in a decoded JSON value holds a secret. Keys are never renamed, so such
// a key would carry the secret to the CLI under a name the upstream chose; the answer holding it is withheld instead.
func secretKeyIn(v any, secrets []string) bool {
	switch t := v.(type) {
	case []any:
		for _, x := range t {
			if secretKeyIn(x, secrets) {
				return true
			}
		}
	case map[string]any:
		for k, x := range t {
			if containsAny(k, secrets) || secretKeyIn(x, secrets) {
				return true
			}
		}
	}
	return false
}

// toolHasSecretKey reports whether a tool carries a secret in any object key, or cannot be checked at all.
func toolHasSecretKey(t *mcp.Tool, secrets []string) bool {
	raw, err := json.Marshal(t)
	if err != nil {
		return true
	}
	v, err := decodeJSON(raw)
	if err != nil {
		return true
	}
	return secretKeyIn(v, secrets)
}

// redactInto decodes raw, withholds it when a key holds a secret, replaces the secrets in its values, and decodes the result
// into out.
func redactInto(ctx context.Context, raw []byte, secrets []string, out any) error {
	v, err := decodeJSON(raw)
	if err != nil {
		return err
	}
	if secretKeyIn(v, secrets) {
		return errAnswerWithheld
	}
	cleaned, err := redactJSON(ctx, v, secrets)
	if err != nil {
		return err
	}
	clean, err := json.Marshal(cleaned)
	if err != nil {
		return err
	}
	return json.Unmarshal(clean, out)
}

// scrubBytes returns b with the secrets replaced. Binary content carries a secret as raw bytes, which the JSON walk
// does not see, because the wire form of such content is encoded.
func scrubBytes(ctx context.Context, b []byte, secrets []string) ([]byte, error) {
	if len(b) == 0 || len(secrets) == 0 {
		return b, nil
	}
	clean, err := redactText(ctx, string(b), secrets)
	if err != nil {
		return nil, err
	}
	return []byte(clean), nil
}

// scrubContent replaces the secrets in the binary parts of a tool answer.
func scrubContent(ctx context.Context, content []mcp.Content, secrets []string) error {
	for _, c := range content {
		var data *[]byte
		switch t := c.(type) {
		case *mcp.ImageContent:
			data = &t.Data
		case *mcp.AudioContent:
			data = &t.Data
		case *mcp.EmbeddedResource:
			if t.Resource != nil {
				data = &t.Resource.Blob
			}
		}
		if data == nil {
			continue
		}
		clean, err := scrubBytes(ctx, *data, secrets)
		if err != nil {
			return err
		}
		*data = clean
	}
	return nil
}

// sameContentKinds reports whether two content lists have the same length and the same kind at each position.
func sameContentKinds(before, after []mcp.Content) bool {
	if len(before) != len(after) {
		return false
	}
	for i := range before {
		if reflect.TypeOf(before[i]) != reflect.TypeOf(after[i]) {
			return false
		}
	}
	return true
}

// redactResult returns the answer of a tool call with the secrets replaced in its text, binary, structured and meta
// values. The flag and the content kinds are the protocol's and are checked after the redaction: if either would change,
// the answer is withheld. A failed answer also loses its meta, which upstream servers use for diagnostics. An answer over
// the bounds of the redaction is refused with errRedactionBudget, and one met by a ended ctx with its error.
func redactResult(ctx context.Context, res *mcp.CallToolResult, secrets []string) (*mcp.CallToolResult, error) {
	if err := scrubContent(ctx, res.Content, secrets); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return nil, err
	}
	var clean mcp.CallToolResult
	if err := redactInto(ctx, raw, secrets, &clean); err != nil {
		return nil, err
	}
	if clean.IsError != res.IsError || !sameContentKinds(res.Content, clean.Content) {
		return nil, errAnswerWithheld
	}
	if res.IsError {
		clean.Meta = nil
	}
	return &clean, nil
}

// redactTools returns the tools that may be listed, with the secrets replaced in their values. A tool whose name holds a
// secret, or whose object keys hold one anywhere, is left out rather than renamed or redacted: the CLI must not be offered a
// name or a shape the upstream never declared. The same holds for a tool whose name the redaction of the whole listing
// would change, as when a secret lies across the names of neighbouring tools: a listed name is always the name the CLI
// can call. The redaction is repeated without such tools until every kept name is unchanged. A listing with no tools
// stays a list.
func redactTools(ctx context.Context, tools []*mcp.Tool, secrets []string) ([]*mcp.Tool, error) {
	kept := make([]*mcp.Tool, 0, len(tools))
	for _, t := range tools {
		if t == nil {
			continue
		}
		name, err := redactText(ctx, t.Name, secrets)
		if err != nil {
			return nil, err
		}
		if name != t.Name || toolHasSecretKey(t, secrets) {
			continue
		}
		kept = append(kept, t)
	}
	for len(kept) > 0 {
		raw, err := json.Marshal(&mcp.ListToolsResult{Tools: kept})
		if err != nil {
			return nil, err
		}
		var clean mcp.ListToolsResult
		if err := redactInto(ctx, raw, secrets, &clean); err != nil {
			return nil, err
		}
		if len(clean.Tools) != len(kept) {
			return nil, errAnswerWithheld
		}
		stable := make([]*mcp.Tool, 0, len(kept))
		for i, t := range clean.Tools {
			if t != nil && t.Name == kept[i].Name {
				stable = append(stable, t)
			}
		}
		if len(stable) == len(kept) {
			return stable, nil
		}
		// The tools whose names changed are left out; the others are searched again without them.
		next := make([]*mcp.Tool, 0, len(stable))
		for i, t := range clean.Tools {
			if t != nil && t.Name == kept[i].Name {
				next = append(next, kept[i])
			}
		}
		kept = next
	}
	return []*mcp.Tool{}, nil
}
