package richtext

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/conversation"
)

// This file is the Go mirror of frontend/shared/src/lib/charts/chartSpec.ts (IMPL-078, specification 09 §3.3): the same
// closed subset of Vega-Lite, the same bounds, the same refusal codes at the same JSON paths, in the same order. A chart
// block is a chart node only when its source passes this check; otherwise it stays a code block, and [Check] says why.
// The two checks are kept equal by the shared corpus test (chart_corpus_test.go and the TypeScript test over the same
// file); change both together.

// ChartIssue is one reason a chart specification is refused, with the place in it. Code is one of json, too_large,
// not_object, mark, data, data_url, too_many_points, too_many_series, too_many_charts, encoding, field, type, value,
// unsupported, reserved — the codes of ChartIssueCode of the shared client.
type ChartIssue struct {
	// Code is the reason.
	Code string
	// Path is the JSON path of the place, such as "encoding.y.field"; empty for the whole specification.
	Path string
}

// Chart refusal codes.
const (
	issueJSON          = "json"
	issueTooLarge      = "too_large"
	issueNotObject     = "not_object"
	issueMark          = "mark"
	issueData          = "data"
	issueDataURL       = "data_url"
	issueTooManyPoints = "too_many_points"
	issueTooManySeries = "too_many_series"
	issueTooManyCharts = "too_many_charts"
	issueEncoding      = "encoding"
	issueField         = "field"
	issueType          = "type"
	issueValue         = "value"
	issueUnsupported   = "unsupported"
	issueReserved      = "reserved"
)

// chartMaxMagnitude and chartMinMagnitude bound the numbers a chart draws (chartLimits of the client).
const (
	chartMaxMagnitude = 1e15
	chartMinMagnitude = 1e-100
	chartDefaultInner = 0.6
	chartMaxInner     = 0.8
	// chartDefaultOuter is the outer radius of a ring that names only an innerRadius: the share of the ring is that radius over this one
	// (the canon of the agents writes {"type":"arc","innerRadius":50}; the client draws the same share, MAX of chartSpec.ts).
	chartDefaultOuter = 100.0
)

// jsonObject is a JSON object that keeps the order JavaScript's Object.keys would give: array-index keys ascending
// first, then the others in the order they were first written; a repeated key keeps its first place and its last value.
type jsonObject struct {
	order []string
	vals  map[string]any
}

func (o *jsonObject) get(key string) (any, bool) {
	v, ok := o.vals[key]
	return v, ok
}

// keys is Object.keys of the object.
func (o *jsonObject) keys() []string {
	var index, rest []string
	for _, k := range o.order {
		if isArrayIndex(k) {
			index = append(index, k)
		} else {
			rest = append(rest, k)
		}
	}
	sort.Slice(index, func(i, j int) bool {
		a, _ := strconv.ParseUint(index[i], 10, 64)
		b, _ := strconv.ParseUint(index[j], 10, 64)
		return a < b
	})
	return append(index, rest...)
}

// isArrayIndex reports a canonical array index, which JavaScript orders before the other keys.
func isArrayIndex(k string) bool {
	if k == "" || len(k) > 10 || (len(k) > 1 && k[0] == '0') {
		return false
	}
	for _, r := range k {
		if r < '0' || r > '9' {
			return false
		}
	}
	n, err := strconv.ParseUint(k, 10, 64)
	return err == nil && n < math.MaxUint32
}

// parseJSON reads one JSON value as JSON.parse would: any syntax error, text after the value, or a nesting the decoder
// refuses is an error; a number past the range of a double is infinite, not an error.
func parseJSON(source string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(source))
	dec.UseNumber()
	v, err := readJSON(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("text after the value")
	}
	return v, nil
}

func readJSON(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		if t == '[' {
			list := []any{}
			for dec.More() {
				v, err := readJSON(dec)
				if err != nil {
					return nil, err
				}
				list = append(list, v)
			}
			_, err := dec.Token()
			return list, err
		}
		obj := &jsonObject{vals: map[string]any{}}
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, _ := keyTok.(string)
			v, err := readJSON(dec)
			if err != nil {
				return nil, err
			}
			if _, seen := obj.vals[key]; !seen {
				obj.order = append(obj.order, key)
			}
			obj.vals[key] = v
		}
		_, err := dec.Token()
		return obj, err
	case json.Number:
		f, err := strconv.ParseFloat(string(t), 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return nil, err
		}
		return f, nil
	default:
		return t, nil
	}
}

type chartChannel struct {
	field, kind string
	stack       string // "zero", "normalize", "none" (explicitly off) or "" (absent)
}

// chartIssues collects the reasons in the order the client lists them.
type chartIssues struct{ list []ChartIssue }

func (c *chartIssues) add(code, path string) {
	c.list = append(c.list, ChartIssue{Code: code, Path: path})
}

func joinPath(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

// unknownKeys refuses every own key of the object that is not in the allowed list; a reserved name is told apart.
func (c *chartIssues) unknownKeys(o *jsonObject, allowed []string, prefix string) {
	for _, key := range o.keys() {
		reserved := chartReserved(key)
		if slices.Contains(allowed, key) && !reserved {
			continue
		}
		code := issueUnsupported
		if reserved {
			code = issueReserved
		}
		c.add(code, joinPath(prefix, key))
	}
}

// chartReserved names an object inherits or that change its prototype: never a key of the data or of a specification.
func chartReserved(key string) bool {
	return key == "__proto__" || key == "constructor" || key == "prototype"
}

// CheckChartSource checks the JSON of a chart fence against the subset: it returns nil for an accepted chart, or every
// reason it is refused for, never a part. A source over [conversation.MaxChartBytes] is not parsed at all.
func CheckChartSource(source string) []ChartIssue {
	if len(source) > conversation.MaxChartBytes {
		return []ChartIssue{{Code: issueTooLarge}}
	}
	// A lone surrogate written as an escape is a different string in JavaScript and the same U+FFFD in Go's decoder, so two names
	// that differ there would meet here: the source is not read by either side.
	if conversation.HasLoneSurrogateEscape(source) {
		return []ChartIssue{{Code: issueJSON}}
	}
	value, err := parseJSON(source)
	if err != nil {
		return []ChartIssue{{Code: issueJSON}}
	}
	return checkChartSpec(value)
}

func checkChartSpec(value any) []ChartIssue {
	root, ok := value.(*jsonObject)
	if !ok {
		return []ChartIssue{{Code: issueNotObject}}
	}
	var is chartIssues
	is.unknownKeys(root, []string{"$schema", "title", "description", "mark", "data", "encoding"}, "")
	// The metadata Vega-Lite names are text; a number or an object there is not a specification the subset reads.
	for _, key := range []string{"$schema", "description"} {
		if raw, has := root.get(key); has {
			if _, isText := raw.(string); !isText {
				is.add(issueValue, key)
			}
		}
	}
	markRaw, _ := root.get("mark")
	markObject, _ := markRaw.(*jsonObject)
	markValue := markRaw
	if markObject != nil {
		markValue, _ = markObject.get("type")
	}
	mark := ""
	if name, isText := markValue.(string); isText && slices.Contains([]string{"bar", "line", "area", "point", "arc"}, name) {
		mark = name
	}
	if mark == "" {
		path := "mark"
		if markObject != nil {
			path = "mark.type"
		}
		is.add(issueMark, path)
	}
	if markObject != nil {
		allowed := []string{"type"}
		if mark == "arc" || mark == "" {
			allowed = []string{"type", "innerRadius", "outerRadius"}
		}
		is.unknownKeys(markObject, allowed, "mark")
	}
	titleRaw, _ := root.get("title")
	is.readTitle(titleRaw, "title")
	dataRaw, _ := root.get("data")
	values := is.readValues(dataRaw)
	encodingRaw, _ := root.get("encoding")
	encoding, _ := encodingRaw.(*jsonObject)
	if encoding == nil {
		is.add(issueEncoding, "encoding")
	} else {
		allowed := []string{"x", "y", "color", "theta"}
		switch mark {
		case "arc":
			allowed = []string{"theta", "color"}
		case "":
		default:
			allowed = []string{"x", "y", "color"}
		}
		is.unknownKeys(encoding, allowed, "encoding")
	}
	channel := func(name string) *chartChannel {
		if encoding == nil {
			return nil
		}
		raw, _ := encoding.get(name)
		return is.readChannel(raw, encodingPresent(encoding, name), "encoding."+name, channelKind{stackable: name == "y", sortable: name == "x" || name == "y"}, values)
	}
	var x, y, theta, color *chartChannel
	if mark != "" && mark != "arc" {
		x, y = channel("x"), channel("y")
	}
	if mark == "arc" {
		theta = channel("theta")
	}
	if encoding != nil && encodingPresent(encoding, "color") {
		color = channel("color")
	}
	is.checkRequired(mark, encoding, x, y, theta, color)
	if values != nil {
		is.checkValues(values, x, y, theta, color, mark == "arc")
	}
	groups := 1
	if color != nil && values != nil && len(is.list) == 0 {
		seen := map[string]bool{}
		for _, row := range values {
			seen[jsString(row.vals[color.field])] = true
		}
		groups = len(seen)
	}
	if groups > conversation.MaxChartSeries {
		is.add(issueTooManySeries, "encoding.color")
	}
	if mark == "arc" && markObject != nil {
		is.readInnerRatio(markObject)
	}
	return is.list
}

func encodingPresent(o *jsonObject, name string) bool {
	_, ok := o.get(name)
	return ok
}

// checkRequired is the part of the check that needs the channels the mark requires.
func (c *chartIssues) checkRequired(mark string, encoding *jsonObject, x, y, theta, color *chartChannel) {
	if mark != "" && mark != "arc" && encoding != nil {
		if !encodingPresent(encoding, "x") {
			c.add(issueEncoding, "encoding.x")
		}
		if !encodingPresent(encoding, "y") {
			c.add(issueEncoding, "encoding.y")
		}
		if y != nil && y.kind != "quantitative" {
			c.add(issueType, "encoding.y.type")
		}
		// A bar stands on an even band of its category: a quantitative x would draw the bars at the wrong places of its scale
		// (review IMPL-078 W19); the client check says the same.
		if mark == "bar" && x != nil && x.kind == "quantitative" {
			c.add(issueType, "encoding.x.type")
		}
	}
	if mark == "arc" && encoding != nil {
		if !encodingPresent(encoding, "theta") {
			c.add(issueEncoding, "encoding.theta")
		}
		if !encodingPresent(encoding, "color") {
			c.add(issueEncoding, "encoding.color")
		}
		if theta != nil && theta.kind != "quantitative" {
			c.add(issueType, "encoding.theta.type")
		}
	}
	if color != nil && color.kind == "quantitative" {
		c.add(issueType, "encoding.color.type")
	}
}

// checkValues is the check of the values the channels read, before any is turned into text or added up.
func (c *chartIssues) checkValues(values []*jsonObject, x, y, theta, color *chartChannel, arc bool) {
	for _, m := range []struct {
		channel *chartChannel
		path    string
	}{{y, "encoding.y.field"}, {theta, "encoding.theta.field"}} {
		if m.channel != nil && slices.ContainsFunc(values, func(row *jsonObject) bool { return !numberOrMissing(row.vals[m.channel.field], arc) }) {
			c.add(issueValue, m.path)
		}
	}
	if y != nil && y.stack == "normalize" && slices.ContainsFunc(values, func(row *jsonObject) bool {
		n, isNumber := row.vals[y.field].(float64)
		return isNumber && n < 0
	}) {
		c.add(issueValue, "encoding.y.stack")
	}
	if x != nil && x.kind == "quantitative" && slices.ContainsFunc(values, func(row *jsonObject) bool { return !drawable(row.vals[x.field]) }) {
		c.add(issueValue, "encoding.x.field")
	}
	if x != nil && x.kind != "quantitative" && slices.ContainsFunc(values, func(row *jsonObject) bool { return !isCategory(row.vals[x.field]) }) {
		c.add(issueValue, "encoding.x.field")
	}
	if color != nil && slices.ContainsFunc(values, func(row *jsonObject) bool { return !isCategory(row.vals[color.field]) }) {
		c.add(issueValue, "encoding.color.field")
	}
}

// drawable is a finite number inside the bounds of the chart.
func drawable(value any) bool {
	n, ok := value.(float64)
	if !ok || math.IsNaN(n) || math.IsInf(n, 0) {
		return false
	}
	return math.Abs(n) <= chartMaxMagnitude && (n == 0 || math.Abs(n) >= chartMinMagnitude)
}

// isCategory is a value that names a category or a series: text, a finite number or a flag.
func isCategory(value any) bool {
	switch v := value.(type) {
	case string, bool:
		return true
	case float64:
		return !math.IsNaN(v) && !math.IsInf(v, 0)
	}
	return false
}

// numberOrMissing is a drawable number; an empty cell (null) is a gap of a line; an arc takes no gaps and no negatives.
func numberOrMissing(value any, arc bool) bool {
	if value == nil {
		return !arc
	}
	n, _ := value.(float64)
	return drawable(value) && (!arc || n >= 0)
}

// readInnerRatio checks the radii of a ring: each one named is finite (the inner one not negative, the outer one positive), and the
// ring is thin enough. Either may be named alone: an innerRadius alone is measured against [chartDefaultOuter], an outerRadius alone
// leaves the ring its default share, and a pie (innerRadius 0) is still a pie.
func (c *chartIssues) readInnerRatio(mark *jsonObject) {
	inner, hasInner := mark.get("innerRadius")
	outer, hasOuter := mark.get("outerRadius")
	if !hasInner && !hasOuter {
		return
	}
	in, _ := inner.(float64)
	out, _ := outer.(float64)
	innerBad := hasInner && (!drawable(inner) || in < 0)
	outerBad := hasOuter && (!drawable(outer) || out <= 0)
	if innerBad {
		c.add(issueValue, "mark.innerRadius")
	}
	if outerBad {
		c.add(issueValue, "mark.outerRadius")
	}
	if innerBad || outerBad || !hasInner {
		return
	}
	if !hasOuter {
		out = chartDefaultOuter
	}
	if in/out > chartMaxInner {
		c.add(issueValue, "mark.innerRadius")
	}
}

// readValues reads the rows of data.values; only inline values (a URL would make the client fetch from a third party).
func (c *chartIssues) readValues(data any) []*jsonObject {
	obj, ok := data.(*jsonObject)
	if !ok {
		c.add(issueData, "data")
		return nil
	}
	if _, has := obj.get("url"); has {
		c.add(issueDataURL, "data.url")
		return nil
	}
	c.unknownKeys(obj, []string{"values"}, "data")
	raw, _ := obj.get("values")
	list, isList := raw.([]any)
	rows := make([]*jsonObject, 0, len(list))
	for _, item := range list {
		row, isRow := item.(*jsonObject)
		if !isRow {
			break
		}
		rows = append(rows, row)
	}
	if !isList || len(list) == 0 || len(rows) != len(list) {
		c.add(issueData, "data.values")
		return nil
	}
	if len(rows) > conversation.MaxChartPoints {
		c.add(issueTooManyPoints, "data.values")
		return nil
	}
	seen := map[string]bool{}
	for index, row := range rows {
		if !c.reservedIn(row, "data.values["+strconv.Itoa(index)+"]", seen, 1) {
			return nil
		}
	}
	return rows
}

// reservedIn refuses a reserved name as a key at any depth of a value of the data, with the place of its first appearance: a name
// of a nested object is no safer than one of the row, as the data is read whole and may be copied key by key. A value nested past
// chartMaxValueDepth levels is refused as a "value" at the place of the first level past the limit, and the walk stops (it returns
// false): the same limit and the same place as the client, whose recursion a longer nesting would break (review IMPL-078 F20).
func (c *chartIssues) reservedIn(value any, path string, seen map[string]bool, depth int) bool {
	switch v := value.(type) {
	case *jsonObject:
		if depth > chartMaxValueDepth {
			c.add(issueValue, path)
			return false
		}
		for _, key := range v.keys() {
			child := path + "." + key
			if chartReserved(key) && !seen[key] {
				seen[key] = true
				c.add(issueReserved, child)
			}
			if !c.reservedIn(v.vals[key], child, seen, depth+1) {
				return false
			}
		}
	case []any:
		if depth > chartMaxValueDepth {
			c.add(issueValue, path)
			return false
		}
		for index, item := range v {
			if !c.reservedIn(item, path+"["+strconv.Itoa(index)+"]", seen, depth+1) {
				return false
			}
		}
	}
	return true
}

// chartMaxValueDepth is how deep a value of a row of the data may nest, the row itself being level 1: a chart draws flat rows, and
// no honest one needs more than a few levels. The mirror of MAX_VALUE_DEPTH of chartSpec.ts.
const chartMaxValueDepth = 16

// channelKind says which optional properties a channel may carry: stack (y) and sort (x and y, only null).
type channelKind struct{ stackable, sortable bool }

// readChannel reads one encoding channel: a field present in every row, a known type and the properties of the subset only.
func (c *chartIssues) readChannel(raw any, present bool, path string, props channelKind, values []*jsonObject) *chartChannel {
	stackable := props.stackable
	if !present {
		return nil
	}
	obj, ok := raw.(*jsonObject)
	var field string
	if ok {
		fieldRaw, _ := obj.get("field")
		field, ok = fieldRaw.(string)
	}
	if !ok || field == "" {
		c.add(issueEncoding, path)
		return nil
	}
	allowed := []string{"field", "type", "title"}
	if stackable {
		allowed = append(allowed, "stack")
	}
	if props.sortable {
		allowed = append(allowed, "sort")
	}
	c.unknownKeys(obj, allowed, path)
	// sort null is the order of the data, as drawn; any other sort is not in the subset and is refused with its place.
	if sortRaw, has := obj.get("sort"); props.sortable && has && sortRaw != nil {
		c.add(issueUnsupported, path+".sort")
	}
	typeRaw, _ := obj.get("type")
	kind, isText := typeRaw.(string)
	if !isText || !slices.Contains([]string{"nominal", "ordinal", "quantitative", "temporal"}, kind) {
		c.add(issueType, path+".type")
		return nil
	}
	for _, row := range values {
		if _, has := row.get(field); !has {
			c.add(issueField, path+".field")
			return nil
		}
	}
	titleRaw, _ := obj.get("title")
	c.readTitle(titleRaw, path+".title")
	out := &chartChannel{field: field, kind: kind}
	if stackable {
		stackRaw, has := obj.get("stack")
		out.stack = c.readStack(stackRaw, has, path+".stack")
	}
	return out
}

// readStack reads stack as the subset knows it: zero (or true), normalize, none (null or false); anything else is refused.
func (c *chartIssues) readStack(raw any, present bool, path string) string {
	if !present {
		return ""
	}
	switch v := raw.(type) {
	case nil:
		return "none"
	case bool:
		if v {
			return "zero"
		}
		return "none"
	case string:
		switch v {
		case "zero", "normalize":
			return v
		}
	}
	c.add(issueValue, path)
	return ""
}

// readTitle reads a title as Vega-Lite writes it: a string, or {"text": string}; nothing else is a title.
func (c *chartIssues) readTitle(raw any, path string) {
	switch v := raw.(type) {
	case nil, string:
		return
	case *jsonObject:
		c.unknownKeys(v, []string{"text"}, path)
		if text, _ := v.get("text"); text != nil {
			if _, isText := text.(string); isText {
				return
			}
		}
	}
	c.add(issueValue, path)
}

// jsString is JavaScript's String(value) of a category: what two rows must share to be one series.
func jsString(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case bool:
		return strconv.FormatBool(v)
	case float64:
		return jsNumber(v)
	}
	return ""
}

// jsNumber is Number::toString of ECMAScript for a finite double.
func jsNumber(f float64) string {
	if f == 0 {
		return "0"
	}
	sign := ""
	if f < 0 {
		sign, f = "-", -f
	}
	exp := strconv.FormatFloat(f, 'e', -1, 64) // d[.ddd]e±XX
	mantissa, power, _ := strings.Cut(exp, "e")
	digits := strings.Replace(mantissa, ".", "", 1)
	e, _ := strconv.Atoi(power)
	k, n := len(digits), e+1 // the value is 0.digits × 10^n
	switch {
	case k <= n && n <= 21:
		return sign + digits + strings.Repeat("0", n-k)
	case 0 < n && n <= 21:
		return sign + digits[:n] + "." + digits[n:]
	case -6 < n && n <= 0:
		return sign + "0." + strings.Repeat("0", -n) + digits
	}
	rest := ""
	if k > 1 {
		rest = "." + digits[1:]
	}
	exponent := n - 1
	signExp := "+"
	if exponent < 0 {
		signExp, exponent = "-", -exponent
	}
	return sign + digits[:1] + rest + "e" + signExp + strconv.Itoa(exponent)
}
