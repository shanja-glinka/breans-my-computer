package workruntime

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/agentsheet"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// A window as an agent writes it, with spaces to trim and the defaults left out.
const askedSheet = `{"button":" Ответить ","title":"Уточнения","blocks":[{"kind":"markdown","text":"Нужно **два** ответа"},{"kind":"question","id":"period","header":"Период","text":"За какой период считать?","type":"single","options":[{"label":"Квартал","description":"Июль–сентябрь"},{"label":"Год"}],"other":true},{"kind":"question","id":"note","header":"Комментарий","text":"Что ещё?","type":"text","required":false}]}`

// The question an ask opens a window with (D-183) keeps the window as the check of the server reads it back: trimmed, with its defaults.
func TestAskForThePersonOpensAWindow(t *testing.T) {
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build the feature")
	r.run(t)
	if _, err := r.report(t, r.execOf(t, "item-1"), action(t, workbridgev1.Action{Action: workbridgev1.ActionAsk, Question: "two answers please", Sheet: json.RawMessage(askedSheet)})); err != nil {
		t.Fatal(err)
	}
	qs := r.st.states[testWorkID].Questions
	if len(qs) != 1 || qs[0].Options != nil {
		t.Fatalf("questions %+v", qs)
	}
	sheet, problems := agentsheet.Read([]byte(qs[0].Sheet))
	if len(problems) > 0 || sheet.Button != "Ответить" || len(sheet.Questions()) != 2 || !sheet.Questions()[0].Required || !sheet.Questions()[0].Other {
		t.Fatalf("the stored window: %v %+v\n%s", problems, sheet, qs[0].Sheet)
	}
	want, _ := agentsheet.Read([]byte(askedSheet))
	if qs[0].Sheet != string(want.Canonical()) {
		t.Fatalf("the stored window is not canonical:\n%s\n%s", qs[0].Sheet, want.Canonical())
	}

	// null is no window, as an absent field is; a window on another action is dropped with the other foreign fields.
	r.send(t, "c2", "item-2", "dev", "and the cache")
	r.run(t)
	if _, err := r.report(t, r.execOf(t, "item-2"), `{"action":"ask","question":"which cache?","sheet":null}`); err != nil {
		t.Fatal(err)
	}
	if qs := r.st.states[testWorkID].Questions; len(qs) != 2 || qs[1].Sheet != "" {
		t.Fatalf("a question with a null window: %+v", qs)
	}
	if n := normalizeAction(workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "done", Sheet: json.RawMessage(askedSheet)}); n.Sheet != nil || n.Text != "done" {
		t.Fatalf("a window on a submit survives: %+v", n)
	}
}

// A window that breaks a limit is refused whole: the output is an invalid action and no question is stored, so nothing is published
// in part (D-183 item 9); the refusal the agent reads names every problem with its path.
func TestAnAskWithABadWindowIsAnInvalidActionAndNamesEveryProblem(t *testing.T) {
	long := strings.Repeat("я", agentsheet.MaxTitleRunes+1)
	for name, sheet := range map[string]string{
		"not an object":   `["a"]`,
		"a long title":    `{"button":"b","title":"` + long + `","blocks":[{"kind":"question","id":"a","header":"A","text":"?","type":"text"}]}`,
		"no questions":    `{"button":"b","title":"t","blocks":[{"kind":"markdown","text":"x"}]}`,
		"an unknown type": `{"button":"b","title":"t","blocks":[{"kind":"question","id":"a","header":"A","text":"?","type":"password"}]}`,
		"a string flag":   `{"button":"b","title":"t","blocks":[{"kind":"question","id":"a","header":"A","text":"?","type":"text","required":"false"}]}`,
		"too large":       `{"button":"b","title":"t","intro":"` + strings.Repeat("x", agentsheet.MaxSpecBytes) + `","blocks":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig()
			r.registerCoopWork(t, true)
			exec := r.startDev(t)
			clock := &stepClock{now: time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)}
			a := workbridgev1.Action{Action: workbridgev1.ActionAsk, Question: "which?", Sheet: json.RawMessage(sheet)}
			if _, err := NewRecordResult(r.st).WithClock(clock).Execute(context.Background(), ResultRequest{WorkID: testWorkID, Report: workstateReport(exec, action(t, a))}); err != nil {
				t.Fatal(err)
			}
			st := r.st.states[testWorkID]
			if it := r.item(t, "item-1"); len(st.Questions) != 0 || it.FailureReason != work.ReasonInvalidActionOutput {
				t.Fatalf("a bad window was kept: reason %q, questions %d", it.FailureReason, len(st.Questions))
			}
		})
	}

	_, err := parseSkillAction(`{"action":"ask","question":"?","sheet":{"title":5,"blocks":[{"kind":"question","id":"a b","header":"A","text":"?","type":"single","options":[{"label":"x"},{"label":"x"}]}]}}`)
	if err == nil {
		t.Fatal("a bad window was taken")
	}
	if strings.Contains(err.Error(), "button") {
		t.Errorf("the button is optional, yet the refusal names it: %v", err)
	}
	for _, want := range []string{"not_text at title", "bad_id at blocks[0].id", "duplicate_option at blocks[0].options[1].label"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q: %v", want, err)
		}
	}
}

// A question has buttons or a window, and a window is for the person: the domain judges the second, the check of the action the first.
func TestAWindowComesInsteadOfButtonsAndForThePersonOnly(t *testing.T) {
	if err := checkAction(workbridgev1.Action{Action: workbridgev1.ActionAsk, Question: "?", Sheet: json.RawMessage(askedSheet), Options: []workbridgev1.ActionOption{{Label: "a", Value: "b"}}}); err == nil {
		t.Fatal("buttons and a window together were taken")
	}
	r := newRig()
	r.registerCoopWork(t, true)
	exec := r.startDev(t)
	clock := &stepClock{now: time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)}
	a := workbridgev1.Action{Action: workbridgev1.ActionAsk, Question: "which?", AddressedTo: "rev", Sheet: json.RawMessage(askedSheet)}
	if _, err := NewRecordResult(r.st).WithClock(clock).Execute(context.Background(), ResultRequest{WorkID: testWorkID, Report: workstateReport(exec, action(t, a))}); err != nil {
		t.Fatal(err)
	}
	if it := r.item(t, "item-1"); len(r.st.states[testWorkID].Questions) != 0 || it.FailureReason != work.ReasonInvalidActionOutput {
		t.Fatalf("a window for a participant was kept: reason %q", it.FailureReason)
	}
}
