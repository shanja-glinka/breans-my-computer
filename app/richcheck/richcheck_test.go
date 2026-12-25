package richcheck

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/richtext"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/conversation"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/notification"
	tools "github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
)

const goodChart = `{"title":"Spend","mark":{"type":"arc","innerRadius":50,"outerRadius":100},"data":{"values":[{"dept":"Sales","share":41},{"dept":"Marketing","share":23},{"dept":"Support","share":36}]},"encoding":{"theta":{"field":"share","type":"quantitative"},"color":{"field":"dept","type":"nominal"}}}`

func fence(spec string) string { return "```chart\n" + spec + "\n```" }

func windowJSON(extraBlock string) json.RawMessage {
	blocks := `{"kind":"question","id":"period","header":"Period","text":"Which period?","type":"single","options":[{"label":"Quarter"},{"label":"Year"}],"other":true}`
	if extraBlock != "" {
		blocks = extraBlock + "," + blocks
	}
	return json.RawMessage(`{"button":"Answer","title":"Details","blocks":[` + blocks + `]}`)
}

func run(t *testing.T, sheetAllowed bool, in Input) Output {
	t.Helper()
	out, err := Check{AllowSheet: sheetAllowed}.Execute(in)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRichCheckAnswersASpoilerAndMasksItForTheNoticeAndTheList(t *testing.T) {
	out := run(t, false, Input{Markdown: "The code word is ||swordfish|| today."})
	want := "The code word is " + conversation.SpoilerMask + " today."
	if !out.OK || len(out.Issues) != 0 || out.Sheet != nil {
		t.Fatalf("out = %+v", out)
	}
	if out.NotificationText != want || out.PreviewText != want {
		t.Fatalf("notification %q, preview %q, want %q", out.NotificationText, out.PreviewText, want)
	}
	if strings.Contains(out.NotificationText+out.PreviewText, "swordfish") {
		t.Fatal("a spoiler reached a place that shows no markup")
	}
	if out.Usage.Characters != len([]rune("The code word is ||swordfish|| today.")) || out.Usage.Nodes.Used == 0 || out.Usage.Nodes.Limit != conversation.MaxContentNodes {
		t.Fatalf("usage = %+v", out.Usage)
	}
}

func TestRichCheckCutsTheNoticeLikeANotificationAndTheListLikeARow(t *testing.T) {
	out := run(t, false, Input{Markdown: strings.Repeat("word ", 200)})
	if n := len([]rune(out.NotificationText)); n != 140 {
		t.Fatalf("notification has %d characters, want 140", n)
	}
	// The row cuts its runes at the bound and marks the cut with one more: the runs of previewSegments.
	if n := len([]rune(out.PreviewText)); n != conversation.PreviewRunes+1 || !strings.HasSuffix(out.PreviewText, "…") {
		t.Fatalf("preview has %d characters, want %d and the mark of a cut", n, conversation.PreviewRunes+1)
	}
}

// The tool shows the message as the places that read it do (review IMPL-078 F19): the row of a list by the words of its runs, a
// notification by its own text, a table as its size and not as its cells.
func TestRichCheckReadsATableAsTheRowAndTheNotificationDo(t *testing.T) {
	source := "Totals:\n\n| Dept | Plan |\n|---|---|\n| Sales | 120 |\n\nsecret: ||swordfish||"
	out := run(t, false, Input{Markdown: source})
	c, err := richtext.Parse(conversation.FormatMarkdown, source)
	if err != nil {
		t.Fatal(err)
	}
	var row strings.Builder
	for _, run := range c.PreviewSegments(conversation.PreviewRunes) {
		row.WriteString(run.Text)
	}
	if out.PreviewText != row.String() || !strings.Contains(out.PreviewText, "Таблица 2×2") || strings.Contains(out.PreviewText, "Sales") {
		t.Fatalf("preview %q, the row reads %q", out.PreviewText, row.String())
	}
	if want := notification.Body(richtext.NotificationText(source)); out.NotificationText != want || strings.Contains(out.NotificationText, "Sales") || strings.Contains(out.NotificationText, "swordfish") {
		t.Fatalf("notification %q, want %q", out.NotificationText, want)
	}
}

func TestRichCheckNamesAChartTheParserRefusesWithItsLineAndPath(t *testing.T) {
	bad := `{"mark":"bar","data":{"values":[{"m":"a","v":1}]},"encoding":{"x":{"field":"m","type":"ordinal"},"y":{"field":"missing","type":"quantitative"}}}`
	out := run(t, false, Input{Markdown: "text\n\n" + fence(bad)})
	if out.OK || len(out.Issues) != 1 || out.Issues[0] != (Issue{Code: "field", Path: "encoding.y.field", Line: 3, Chart: 1}) {
		t.Fatalf("out = %+v", out)
	}
	if out.Usage.Charts.Used != 0 || out.Usage.Charts.Limit != conversation.MaxChartsPerMessage {
		t.Fatalf("a refused chart is not a chart: %+v", out.Usage)
	}
}

func TestRichCheckCountsTheRowsOfTheLargestChart(t *testing.T) {
	out := run(t, false, Input{Markdown: fence(goodChart)})
	if !out.OK || out.Usage.Charts.Used != 1 || out.Usage.ChartPoints.Used != 3 || out.Usage.ChartPoints.Limit != conversation.MaxChartPoints {
		t.Fatalf("out = %+v", out)
	}
}

// TestRichCheckAcceptsTheRingOfTheCanonExample pins what the check taught the first time it ran and the product then changed: the arc of
// the example of specification 09 section 5.1 names "innerRadius" without "outerRadius", which is valid Vega-Lite, and an agent writes
// it; the chart check takes either radius alone (the inner one against the default outer radius).
func TestRichCheckAcceptsTheRingOfTheCanonExample(t *testing.T) {
	ring := `{"title":"Spend","mark":{"type":"arc","innerRadius":50},"data":{"values":[{"dept":"Sales","share":41},{"dept":"Marketing","share":23}]},"encoding":{"theta":{"field":"share","type":"quantitative"},"color":{"field":"dept","type":"nominal"}}}`
	if out := run(t, false, Input{Markdown: fence(ring)}); !out.OK || len(out.Issues) != 0 || out.Usage.Charts.Used != 1 {
		t.Fatalf("out = %+v", out)
	}
	// The ring the default outer radius cannot hold is still refused, with the path of the field.
	thin := strings.Replace(ring, `"innerRadius":50`, `"innerRadius":90`, 1)
	out := run(t, false, Input{Markdown: fence(thin)})
	if out.OK || len(out.Issues) != 1 || out.Issues[0].Code != "value" || out.Issues[0].Path != "mark.innerRadius" {
		t.Fatalf("out = %+v", out.Issues)
	}
}

func TestRichCheckRefusesAFifthChart(t *testing.T) {
	out := run(t, false, Input{Markdown: strings.Repeat(fence(goodChart)+"\n\n", 5)})
	if out.OK || out.Usage.Charts.Used != 4 || len(out.Issues) != 1 || out.Issues[0].Code != "too_many_charts" || out.Issues[0].Chart != 5 {
		t.Fatalf("out = %+v", out)
	}
}

func TestRichCheckSaysWhyASourceIsRefusedAndStillMasksItsSpoiler(t *testing.T) {
	out := run(t, false, Input{Markdown: "||secret|| " + strings.Repeat("x", conversation.MaxContentSourceBytes)})
	if out.OK || len(out.Issues) != 1 || out.Issues[0].Code != conversation.RejectTooLong {
		t.Fatalf("out = %+v", out)
	}
	if strings.Contains(out.NotificationText+out.PreviewText, "secret") || !strings.HasPrefix(out.NotificationText, conversation.SpoilerMask) {
		t.Fatalf("a refused source shows its spoiler: notification %q", out.NotificationText)
	}
}

func TestRichCheckChecksAWindowAndTheMarkdownInIt(t *testing.T) {
	ok := run(t, true, Input{Markdown: "I need one answer.", Sheet: windowJSON("")})
	if !ok.OK || ok.Sheet == nil || !ok.Sheet.OK || ok.Sheet.Questions.Used != 1 || ok.Sheet.Questions.Limit != 10 || ok.Sheet.Blocks.Limit != 24 {
		t.Fatalf("ok = %+v sheet %+v", ok, ok.Sheet)
	}
	// A window alone is a check too: the text of the message may be checked apart.
	alone := run(t, true, Input{Sheet: windowJSON("")})
	if !alone.OK || alone.Usage.Characters != 0 {
		t.Fatalf("alone = %+v", alone)
	}
	badChart := `{"kind":"markdown","text":"` + strings.ReplaceAll(strings.ReplaceAll(fence(`{"mark":"pie3d"}`), "\n", `\n`), `"`, `\"`) + `"}`
	inner := run(t, true, Input{Markdown: "x", Sheet: windowJSON(badChart)})
	if inner.OK || len(inner.Issues) == 0 || inner.Issues[0].In != "blocks[0].text" || inner.Issues[0].Code != "mark" || inner.Issues[0].Line != 1 {
		t.Fatalf("inner = %+v", inner)
	}
}

func TestRichCheckNamesTheProblemsOfAWindowWithTheirPaths(t *testing.T) {
	raw := json.RawMessage(`{"button":"Answer","title":"Details","blocks":[{"kind":"question","id":"Bad Id","header":"Period","text":"Which?","type":"single","options":[{"label":"Only one"}]}]}`)
	out := run(t, true, Input{Markdown: "x", Sheet: raw})
	if out.OK || out.Sheet == nil || out.Sheet.OK {
		t.Fatalf("out = %+v", out)
	}
	codes := map[string]string{}
	for _, p := range out.Sheet.Problems {
		codes[p.Code] = p.Path
	}
	if codes["bad_id"] != "blocks[0].id" || codes["too_few_options"] != "blocks[0].options" {
		t.Fatalf("problems = %+v", out.Sheet.Problems)
	}
	tooBig := run(t, true, Input{Sheet: json.RawMessage(`{"button":"` + strings.Repeat("x", 17<<10) + `"}`)})
	if tooBig.OK || len(tooBig.Sheet.Problems) != 1 || tooBig.Sheet.Problems[0].Code != "too_large" || tooBig.Sheet.Bytes.Used <= tooBig.Sheet.Bytes.Limit {
		t.Fatalf("tooBig = %+v", tooBig.Sheet)
	}
	notJSON := run(t, true, Input{Sheet: json.RawMessage(`{"button":`)})
	if notJSON.OK || notJSON.Sheet.Problems[0].Code != "not_json" {
		t.Fatalf("notJSON = %+v", notJSON.Sheet)
	}
}

func TestRichCheckRefusesWhatIsNotACheck(t *testing.T) {
	for name, in := range map[string]struct {
		allow bool
		in    Input
	}{
		"nothing":                {true, Input{}},
		"a window where none is": {false, Input{Markdown: "x", Sheet: windowJSON("")}},
		"not UTF-8":              {false, Input{Markdown: "a\xffb"}},
	} {
		if _, err := (Check{AllowSheet: in.allow}).Execute(in.in); !errors.Is(err, tools.ErrInvalid) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
