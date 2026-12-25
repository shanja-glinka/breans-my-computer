package worksqlite

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestDecisionsAppearInThePayloadOnlyWhenTheActiveListChanged (IMPL-071, D-147): a transition that changes the active entries carries the whole list as
// Payload.Decisions, one that removes the last entry carries an empty list (not a missing one), and a transition that leaves them alone carries no
// member for them.
func TestDecisionsAppearInThePayloadOnlyWhenTheActiveListChanged(t *testing.T) {
	prev, next := legacyPair()
	raw, err := encodeChanges(changedPayload(prev, true, next))
	if err != nil || strings.Contains(string(raw), "decisions") {
		t.Fatalf("a plain transition has a decisions member (%v):\n%s", err, raw)
	}
	next.Decisions = []work.Decision{{ID: "d1", Text: "No third-party libraries.", AtMs: 1500}, {ID: "d2", Text: "Old.", AtMs: 1600, Removed: true, RemovedAtMs: 1700}}
	raw, err = encodeChanges(changedPayload(prev, true, next))
	if err != nil {
		t.Fatal(err)
	}
	const want = `"decisions":{"entries":[{"id":"d1","text":"No third-party libraries.","atMs":1500}]}`
	if !strings.Contains(string(raw), want) {
		t.Fatalf("payload lacks %s:\n%s", want, raw)
	}
	later := next
	later.NextSeq++
	raw, err = encodeChanges(changedPayload(next, true, later))
	if err != nil || strings.Contains(string(raw), "decisions") {
		t.Fatalf("an unchanged journal is repeated (%v):\n%s", err, raw)
	}
	emptied := next
	emptied.Decisions = append([]work.Decision(nil), next.Decisions...)
	emptied.Decisions[0].Removed = true
	emptied.NextSeq++
	raw, err = encodeChanges(changedPayload(next, true, emptied))
	if err != nil || !strings.Contains(string(raw), `"decisions":{"entries":[]}`) {
		t.Fatalf("an emptied journal is not carried as an empty list (%v):\n%s", err, raw)
	}
	var p workbridgev1.Payload
	if err := json.Unmarshal(raw, &p); err != nil || p.Decisions == nil || len(p.Decisions.Entries) != 0 {
		t.Fatalf("decoded = %+v (%v)", p.Decisions, err)
	}
}

// TestTheSnapshotCarriesTheActiveJournalOnly: a work with active entries has them in a chunk of its baseline, a work whose entries all went has none.
func TestTheSnapshotCarriesTheActiveJournalOnly(t *testing.T) {
	_, st := legacyPair()
	st.Decisions = []work.Decision{{ID: "d1", Text: "Keep.", AtMs: 5}, {ID: "d2", Text: "Gone.", AtMs: 6, Removed: true, RemovedAtMs: 7}}
	chunks, err := snapshotChunks(st)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, c := range chunks {
		var p workbridgev1.Payload
		if err := json.Unmarshal(c, &p); err != nil {
			t.Fatal(err)
		}
		if p.Decisions != nil {
			found++
			if len(p.Decisions.Entries) != 1 || p.Decisions.Entries[0].ID != "d1" {
				t.Fatalf("snapshot entries = %+v", p.Decisions.Entries)
			}
		}
	}
	if found != 1 {
		t.Fatalf("%d chunks carry the journal, want 1", found)
	}
	st.Decisions[0].Removed = true
	chunks, err = snapshotChunks(st)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range chunks {
		if strings.Contains(string(c), "decisions") {
			t.Fatalf("a journal with no active entry is in the baseline: %s", c)
		}
	}
}
