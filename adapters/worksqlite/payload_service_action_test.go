package worksqlite

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestAServiceActionIsInThePayloadOnlyWhenTheResultHasOne (IMPL-071 N31): the payload of a result carries the word of the
// service action that wrote its text, and the payload of a result in the words of a participant has no member for it, so every
// payload of before encodes as it did.
func TestAServiceActionIsInThePayloadOnlyWhenTheResultHasOne(t *testing.T) {
	plain := resultOf(work.Result{ItemID: "i1", AttemptID: "a1", SubmittedBy: "p1", Text: "Accepted part one."}, nil)
	raw, err := json.Marshal(plain)
	if err != nil || strings.Contains(string(raw), "serviceAction") {
		t.Fatalf("a plain result has a service action member (%v): %s", err, raw)
	}
	marked := resultOf(work.Result{ItemID: "i1", AttemptID: "a1", SubmittedBy: "p1", Text: "Accepted part i2.", ServiceAction: "accepted_part"}, nil)
	raw, err = json.Marshal(marked)
	if err != nil || !strings.Contains(string(raw), `"serviceAction":"accepted_part"`) {
		t.Fatalf("a marked result lacks its service action (%v): %s", err, raw)
	}
	var back workbridgev1.PayloadResult
	if err := json.Unmarshal(raw, &back); err != nil || back.ServiceAction != "accepted_part" {
		t.Fatalf("decoded result = %+v (%v)", back, err)
	}
}

// TestResultsOfAnotherServiceActionAreNotEqual: two results with the same words and another service action are not the same
// result, so the store writes the one that changed.
func TestResultsOfAnotherServiceActionAreNotEqual(t *testing.T) {
	a := work.Result{ItemID: "i1", AttemptID: "a1", SubmittedBy: "p1", Text: "Accepted part i2.", ServiceAction: "accepted_part"}
	b := a
	b.ServiceAction = ""
	if resultEqual(&a, &b) || !resultEqual(&a, &a) {
		t.Fatal("results of another service action are equal")
	}
}
