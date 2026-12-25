package worksqlite

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestTheHandoffAndTheContinuationAreInThePayloadOfTheAttempt (IMPL-072 A1, A4): the payload of an attempt carries the handoff the
// participant left and the way its turn began, and the payload of an attempt that has neither has no member for them, so every payload of
// before encodes as it did.
func TestTheHandoffAndTheContinuationAreInThePayloadOfTheAttempt(t *testing.T) {
	plain, err := json.Marshal(attemptOf(work.Attempt{ID: "a1", ItemID: "i1", Generation: 1}))
	if err != nil || strings.Contains(string(plain), "handoff") || strings.Contains(string(plain), "continuation") {
		t.Fatalf("a plain attempt has a member of the handoff (%v): %s", err, plain)
	}
	h := &work.Handoff{Done: "parsed", Remaining: "tests", Next: "run them", Rejected: "a regex", Effects: "mail?", Sources: []string{"a.go"}, AtMs: 42}
	raw, err := json.Marshal(attemptOf(work.Attempt{ID: "a1", ItemID: "i1", Generation: 1, Handoff: h, Continuation: work.ContinuationResumed}))
	if err != nil {
		t.Fatal(err)
	}
	var back workbridgev1.PayloadAttempt
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	got := back.Handoff
	if got == nil || got.Done != "parsed" || got.Remaining != "tests" || got.Next != "run them" || got.Rejected != "a regex" || got.Effects != "mail?" ||
		len(got.Sources) != 1 || got.Sources[0] != "a.go" || got.AtMs != 42 || back.Continuation != "resumed" {
		t.Fatalf("decoded attempt = %+v handoff %+v, want the handoff and the continuation", back, got)
	}
	// The payload does not share the references with the state it was made from.
	h.Sources[0] = "changed"
	if got.Sources[0] != "a.go" {
		t.Fatal("the payload shares its references with the handoff")
	}
}
