package workruntime

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/agentsheet"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/conversation"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const (
	goodChart = `{"title":"Revenue","mark":"bar","data":{"values":[{"m":"Sep","v":120},{"m":"Oct","v":180}]},"encoding":{"x":{"field":"m","type":"ordinal"},"y":{"field":"v","type":"quantitative"}}}`
	// badChart names a field the rows do not have, so the check of the parser refuses it and the fence would stay a code block.
	badChart = `{"title":"Revenue","mark":"bar","data":{"values":[{"m":"Sep","v":120}]},"encoding":{"x":{"field":"nope","type":"ordinal"},"y":{"field":"v","type":"quantitative"}}}`
)

func fenced(spec string) string { return "```chart\n" + spec + "\n```" }

func jsonString(t *testing.T, s string) string {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// windowWith is a window whose intro and one markdown block are the given markdown.
func windowWith(t *testing.T, intro, block string) string {
	t.Helper()
	return `{"title":"T","intro":` + jsonString(t, intro) + `,"blocks":[{"kind":"markdown","text":` + jsonString(t, block) + `},{"kind":"question","id":"q","header":"Q","text":"?","type":"text"}]}`
}

// F05 of the review of IMPL-078 (D-183 item 9), Work: the markdown inside a window is read as a message is, when the action is taken. A chart
// that does not pass the parser is a structural error with its place (the field of the window and the chart), and the agent corrects it; a
// good chart passes.
func TestTheMarkdownOfAWindowIsReadWhenTheActionIsTaken(t *testing.T) {
	ask := func(sheet string) (workbridgev1.Action, error) {
		return parseSkillAction(`{"action":"ask","question":"?","sheet":` + sheet + `}`)
	}
	if _, err := ask(windowWith(t, "intro "+fenced(goodChart), "block "+fenced(goodChart))); err != nil {
		t.Fatalf("a window with good charts: %v", err)
	}
	for name, c := range map[string]struct{ sheet, want string }{
		"the intro":          {windowWith(t, fenced(badChart), "plain"), "the markdown in intro is refused"},
		"a block":            {windowWith(t, "plain", fenced(badChart)), "the markdown in blocks[0].text is refused"},
		"a chart of no JSON": {windowWith(t, "plain", fenced("{not json")), "the markdown in blocks[0].text is refused"},
	} {
		_, err := ask(c.sheet)
		if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "chart 1, line ") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Through the output of a run too: the output is an invalid action as a whole, so no part of the turn is kept.
	if _, err := parseAction(`{"action":"ask","question":"?","sheet":` + windowWith(t, "plain", fenced(badChart)) + `}`); err == nil {
		t.Error("the output of a run with a bad chart in its window was taken")
	}
}

// F05, the actions of Work: the result, the question, the remarks of a verdict and the messages of the turn are read the same way; the fields that
// the kind of the action does not use may hold prose and are not read (see checkAction).
func TestTheTextsOfAnActionAreReadAsAMessageIs(t *testing.T) {
	bad := fenced(badChart)
	for name, output := range map[string]string{
		"a result":   `{"action":"submit","text":` + jsonString(t, "done\n"+bad) + `}`,
		"a question": `{"action":"ask","question":` + jsonString(t, bad) + `}`,
		"remarks":    `{"action":"review_verdict","verdict":"changes_requested","remarks":` + jsonString(t, bad) + `}`,
		"a message":  `{"action":"continue","messages":[{"to":"bob","kind":"note","text":` + jsonString(t, bad) + `}]}`,
	} {
		if _, err := parseSkillAction(output); err == nil || !strings.Contains(err.Error(), "is refused: ") || !strings.Contains(err.Error(), "chart 1, line ") {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, output := range map[string]string{
		"a good result":         `{"action":"submit","text":` + jsonString(t, "done\n"+fenced(goodChart)) + `}`,
		"a note an ask drops":   `{"action":"ask","question":"?","text":` + jsonString(t, bad) + `}`,
		"a result of no markup": `{"action":"submit","text":"plain words"}`,
	} {
		if _, err := parseSkillAction(output); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A long list that the parser takes is no problem.
	long := strings.Repeat("- a\n", 50)
	if _, err := parseSkillAction(`{"action":"submit","text":` + jsonString(t, long) + `}`); err != nil {
		t.Errorf("a long list: %v", err)
	}
}

// F05 of the debt of IMPL-078 (27.11): a reason with no line is the refusal of the whole source (here a callout title over its bound). It
// reaches the agent as the reasons with a line do, with its code and the place it names, in every text of the action and in a window.
func TestAReasonWithNoLineReachesTheAgent(t *testing.T) {
	refused := "> [!note] " + strings.Repeat("я", conversation.MaxCalloutTitleRunes+1) + "\n> body"
	for name, output := range map[string]string{
		"a result":  `{"action":"submit","text":` + jsonString(t, refused) + `}`,
		"a message": `{"action":"continue","messages":[{"to":"bob","kind":"note","text":` + jsonString(t, refused) + `}]}`,
		"a window":  `{"action":"ask","question":"?","sheet":` + windowWith(t, "plain", refused) + `}`,
	} {
		_, err := parseSkillAction(output)
		if err == nil || !strings.Contains(err.Error(), "is refused: too_complex at callout title") || strings.Contains(err.Error(), "line") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// exactWindow is the compact source of a window of exactly n bytes; its only question is a text one without "required", which the canonical
// form writes, so the form that is stored is longer than the source.
func exactWindow(t *testing.T, n int) string {
	t.Helper()
	build := func(filler int) string {
		return `{"title":"T","intro":"` + strings.Repeat("i", filler) + `","blocks":[{"kind":"markdown","text":"` + strings.Repeat("x", 3900) + `"},{"kind":"markdown","text":"` + strings.Repeat("y", 3900) + `"},{"kind":"markdown","text":"` + strings.Repeat("z", 3900) + `"},{"kind":"markdown","text":"` + strings.Repeat("w", 3900) + `"},{"kind":"question","id":"q","header":"Q","text":"?","type":"text"}]}`
	}
	body := build(0)
	body = build(n - len(body))
	if len(body) != n {
		t.Fatalf("the sample is %d bytes, want %d", len(body), n)
	}
	return body
}

// F12 of the review of IMPL-078: a window of exactly the limit of the source is taken, and its canonical form, which is longer, is stored and
// read back by every reader of a stored form; the source limit is applied once.
func TestAWindowOfExactlyTheSourceLimitIsTakenAndStored(t *testing.T) {
	source := exactWindow(t, agentsheet.MaxSpecBytes)
	act, err := parseSkillAction(`{"action":"ask","question":"?","sheet":` + source + `}`)
	if err != nil {
		t.Fatalf("a window of exactly %d bytes: %v", agentsheet.MaxSpecBytes, err)
	}
	if len(act.Sheet) <= agentsheet.MaxSpecBytes || len(act.Sheet) > agentsheet.MaxCanonicalBytes || len(act.Sheet) > work.MaxSheetBytes {
		t.Fatalf("the canonical form is %d bytes (source bound %d, canonical bound %d, core bound %d)", len(act.Sheet), agentsheet.MaxSpecBytes, agentsheet.MaxCanonicalBytes, work.MaxSheetBytes)
	}
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build the feature")
	r.run(t)
	if _, err := r.report(t, r.execOf(t, "item-1"), action(t, workbridgev1.Action{Action: workbridgev1.ActionAsk, Question: "?", Sheet: json.RawMessage(source)})); err != nil {
		t.Fatal(err)
	}
	qs := r.st.states[testWorkID].Questions
	if it := r.item(t, "item-1"); len(qs) != 1 || it.FailureReason != "" {
		t.Fatalf("the window was not kept: %d questions, failure %q", len(qs), it.FailureReason)
	}
	if _, list := agentsheet.ReadStored([]byte(qs[0].Sheet)); len(list) != 0 {
		t.Fatalf("the stored window does not read back: %v", list)
	}
	// One byte over the source limit is still refused, whole.
	if _, err := parseSkillAction(`{"action":"ask","question":"?","sheet":` + exactWindow(t, agentsheet.MaxSpecBytes+1) + `}`); err == nil || !strings.Contains(err.Error(), "too_large") {
		t.Fatalf("a window over the source limit: %v", err)
	}
	// A source within its limit whose canonical form is over its own (line separators, which the canonical form writes as six bytes) is refused whole.
	var blocks []string
	for range 6 {
		blocks = append(blocks, `{"kind":"markdown","text":"`+strings.Repeat("a\u2028", 650)+`"}`)
	}
	heavy := `{"title":"T","blocks":[` + strings.Join(blocks, ",") + `,{"kind":"question","id":"q","header":"Q","text":"?","type":"text"}]}`
	if _, err := parseSkillAction(`{"action":"ask","question":"?","sheet":` + heavy + `}`); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("too_large at (the whole window) (limit %d)", agentsheet.MaxCanonicalBytes)) {
		t.Fatalf("a window whose canonical form is over its bound: %v", err)
	}
}

// A window of an ask comes by the native route (work_prepare declares "sheet", see the test of its schema in workparticipantmcp). The strict
// output schemas do not declare it, but a window that comes that way is taken and judged the same.
func TestBothRoutesOfWorkTakeAWindow(t *testing.T) {
	window := windowWith(t, "intro", "block")
	for route, parse := range map[string]func(string) (workbridgev1.Action, error){"the native route": parseSkillAction, "the route of the strict output": parseAction} {
		act, err := parse(`{"action":"ask","question":"?","sheet":` + window + `}`)
		if err != nil || len(act.Sheet) == 0 {
			t.Errorf("%s: the window of an ask is not taken: %v", route, err)
		}
	}
}
