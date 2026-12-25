package workapi

import (
	"encoding/json"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestTheConditionCommandDecodesIntoTheDomainInput (IMPL-067 10C): the owner's command names the root assignment in
// item_id, the message of a person in message_id and the interpretation in text; the actor is filled by the use case.
func TestTheConditionCommandDecodesIntoTheDomainInput(t *testing.T) {
	in, p, err := commandInput(workv1.OpCondition, json.RawMessage(`{"item_id":"root","message_id":"m-1","text":"no MySQL"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := work.RecordConditionInput{RootItemID: "root", MessageID: "m-1", Interpretation: "no MySQL"}
	if got, ok := in.(work.RecordConditionInput); !ok || got != want {
		t.Fatalf("input = %#v, want %#v", in, want)
	}
	if p.ItemID != "root" {
		t.Fatalf("payload = %+v, want the root named as the touched item", p)
	}
	if _, _, err := commandInput(workv1.OpCondition, json.RawMessage(`{"item_id":"root","unknown":1}`)); err == nil {
		t.Fatal("a payload with an unknown field is accepted")
	}
	// A NUL in any free text is refused before the command, line breaks stay (F7).
	for _, raw := range []string{
		`{"item_id":"root","message_id":"m","text":"\u0000"}`,
		`{"item_id":"root","message_id":"m","text":"a\u0000b"}`,
	} {
		if _, _, err := commandInput(workv1.OpCondition, json.RawMessage(raw)); err == nil {
			t.Errorf("%s is accepted", raw)
		}
	}
	for op, raw := range map[string]string{
		workv1.OpAcceptMessage: `{"item_id":"i","message_id":"m","text":"x\u0000"}`,
		workv1.OpDelegate:      `{"execution_request_id":"e","child_item_id":"c","target_id":"t","goal":"g\u0000"}`,
		workv1.OpReconcile:     `{"item_id":"i","execution_request_id":"e","finding":"happened","evidence":["ok","e\u0000"]}`,
	} {
		if _, _, err := commandInput(op, json.RawMessage(raw)); err == nil {
			t.Errorf("%s %s is accepted", op, raw)
		}
	}
	if in, _, err := commandInput(workv1.OpCondition, json.RawMessage(`{"item_id":"root","message_id":"m","text":"one\ntwo\r\n\tthree"}`)); err != nil || in.(work.RecordConditionInput).Interpretation != "one\ntwo\r\n\tthree" {
		t.Fatalf("an interpretation with line breaks: %v", err)
	}
}
