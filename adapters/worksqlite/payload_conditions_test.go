package worksqlite

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestConditionsAppearInThePayloadOnlyWhenRecorded: a transition that records a condition carries it with the
// interpretation as a text, the stale mark of an attempt is a member only when set, and the payload of a state without
// conditions is the bytes it was (TestLegacyPayloadBytesAreUnchanged pins them).
func TestConditionsAppearInThePayloadOnlyWhenRecorded(t *testing.T) {
	prev, next := legacyPair()
	next.Conditions = []work.Condition{{ID: "c1", RootItemID: "i1", MessageID: "m1", Interpretation: "no MySQL", AuthorID: "o", Seq: 9, ExecutionRequestID: "ex-1"}}
	next.Attempts[0].StaleConditions = true
	raw, err := encodeChanges(changedPayload(prev, true, next))
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{
		`"staleConditions":true`,
		`"conditions":[{"id":"c1","rootItemId":"i1","messageId":"m1","authorId":"o","seq":9,"text":{"text":"no MySQL","truncated":false,"size":8,`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("payload lacks %s:\n%s", want, got)
		}
	}

	// The condition is written once: a later transition that changes nothing about it carries no condition.
	later := next
	later.NextSeq++
	again, err := encodeChanges(changedPayload(next, true, later))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(again), "conditions") {
		t.Errorf("a condition that was already written is written again:\n%s", again)
	}

	// An empty interpretation is still a text, so Core projects the condition as a record of its own.
	next.Conditions[0].Interpretation = ""
	raw, err = encodeChanges(changedPayload(prev, true, next))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"text":{"text":"","truncated":false,"size":0,`) {
		t.Errorf("an empty interpretation has no text:\n%s", raw)
	}
}

// TestSnapshotChunksCarryTheConditions: a baseline holds every condition, in its own list, and the chunk of a state
// without conditions has no such member.
func TestSnapshotChunksCarryTheConditions(t *testing.T) {
	_, next := legacyPair()
	chunks, err := snapshotChunks(next)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(chunks[0]), "conditions") {
		t.Fatalf("the chunk of a state without conditions has a conditions member:\n%s", chunks[0])
	}
	next.Conditions = []work.Condition{{ID: "c1", RootItemID: "i1", MessageID: "m1", Interpretation: "x", AuthorID: "o", Seq: 9}}
	chunks, err = snapshotChunks(next)
	if err != nil {
		t.Fatal(err)
	}
	var p workbridgev1.Payload
	if err := json.Unmarshal(chunks[0], &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Conditions) != 1 || p.Conditions[0].ID != "c1" || p.Conditions[0].Text == nil || p.Conditions[0].Text.Text != "x" {
		t.Fatalf("snapshot conditions = %+v", p.Conditions)
	}
}

func TestEqualAttemptsSeeTheStaleMark(t *testing.T) {
	a := work.Attempt{ID: "a"}
	b := a
	b.StaleConditions = true
	if attemptScalarsEqual(a, b) {
		t.Fatal("a stale mark is not a change of the attempt")
	}
}
