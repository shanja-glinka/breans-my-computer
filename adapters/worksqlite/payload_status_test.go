package worksqlite

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestStatusAppearsInThePayloadOnlyWhenItChanged (10F-A, K92): a transition that publishes a version carries it, as the
// shared Payload.Status; a transition that leaves the stored status alone, and a state without one, carry no member for it, so
// the bytes of every other payload are what they were. The fields of an observation item are no part of the payload.
func TestStatusAppearsInThePayloadOnlyWhenItChanged(t *testing.T) {
	prev, next := legacyPair()
	raw, err := encodeChanges(changedPayload(prev, true, next))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "status") {
		t.Fatalf("a plain transition has a status member:\n%s", raw)
	}

	next.Status = &work.WorkStatus{Text: "going well", BasisSeq: 3, AuthorID: work.CooperatorID, AtMs: 1500, Version: 1}
	raw, err = encodeChanges(changedPayload(prev, true, next))
	if err != nil {
		t.Fatal(err)
	}
	const want = `"status":{"text":"going well","basisSeq":3,"authorId":"svc:cooperator","atMs":1500,"version":1}`
	if !strings.Contains(string(raw), want) {
		t.Fatalf("payload lacks %s:\n%s", want, raw)
	}
	var p workbridgev1.Payload
	if err := json.Unmarshal(raw, &p); err != nil || p.Status == nil || p.Status.Version != 1 || p.Status.Text != "going well" {
		t.Fatalf("decoded status = %+v (%v)", p.Status, err)
	}

	// The next transition does not repeat the status it did not change, and a new version replaces it.
	later := next
	later.NextSeq++
	raw, err = encodeChanges(changedPayload(next, true, later))
	if err != nil || strings.Contains(string(raw), "status") {
		t.Fatalf("an unchanged status is repeated (%v):\n%s", err, raw)
	}
	later.Status = &work.WorkStatus{Text: "done", BasisSeq: 4, AuthorID: work.CooperatorID, AtMs: 1600, Version: 2}
	raw, err = encodeChanges(changedPayload(next, true, later))
	if err != nil || !strings.Contains(string(raw), `"version":2`) {
		t.Fatalf("a new version is not carried (%v):\n%s", err, raw)
	}

	// The observation item is projected as any item: its range stays on the computer.
	obs := work.Item{
		ID: "o1", WorkID: "w", AuthorID: work.CooperatorID, LeadID: work.AmbientID, AssigneeID: work.AmbientID, Goal: "look",
		Kind: work.ItemKindObservation, State: work.ItemReady, Revision: 2, AcceptedSeq: 3, ObservesItemID: "i1", ObserveSinceSeq: 1, ObserveUpToSeq: 2,
	}
	next2 := next
	next2.Items = append(append([]work.Item(nil), next.Items...), obs)
	raw, err = encodeChanges(changedPayload(next, true, next2))
	if err != nil || !strings.Contains(string(raw), `"kind":"observation"`) || strings.Contains(strings.ToLower(string(raw)), "observes") || strings.Contains(string(raw), "UpToSeq") {
		t.Fatalf("observation item payload (%v):\n%s", err, raw)
	}
}

// TestSnapshotChunksCarryTheStatus: a baseline holds the last status, so a restart or a new baseline keeps it for Core, and
// the chunk of a state without one has no member for it.
func TestSnapshotChunksCarryTheStatus(t *testing.T) {
	_, next := legacyPair()
	chunks, err := snapshotChunks(next)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(chunks[0]), "status") {
		t.Fatalf("the chunk of a state without a status has a member for it:\n%s", chunks[0])
	}
	next.Status = &work.WorkStatus{Text: "going well", BasisSeq: 3, AuthorID: work.CooperatorID, AtMs: 1500, Version: 3}
	chunks, err = snapshotChunks(next)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, raw := range chunks {
		var p workbridgev1.Payload
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		if p.Status != nil {
			found++
			if *p.Status != (workbridgev1.PayloadStatus{Text: "going well", BasisSeq: 3, AuthorID: work.CooperatorID, AtMs: 1500, Version: 3}) {
				t.Fatalf("snapshot status = %+v", *p.Status)
			}
		}
	}
	if found != 1 {
		t.Fatalf("%d chunks carry the status, want one", found)
	}
}

// TestAStatusAtItsBoundFitsAChunkAndAnEvent: the largest status the domain accepts, with the largest goal of an observation,
// encodes within the bound of an event payload and of a snapshot chunk.
func TestAStatusAtItsBoundFitsAChunkAndAnEvent(t *testing.T) {
	prev, next := legacyPair()
	next.Status = &work.WorkStatus{Text: strings.Repeat("я", work.MaxStatusBytes/2), BasisSeq: 3, AuthorID: work.CooperatorID, AtMs: 1500, Version: 1}
	if _, err := encodeChanges(changedPayload(prev, true, next)); err != nil {
		t.Fatalf("a status at its bound does not fit an event: %v", err)
	}
	if _, err := snapshotChunks(next); err != nil {
		t.Fatalf("a status at its bound does not fit a chunk: %v", err)
	}
	if work.MaxStatusBytes != workbridgev1.MaxStatusBytes || work.MaxObserveGoalBytes != workbridgev1.MaxObserveGoalBytes {
		t.Fatal("the bounds of the domain and of the wire differ")
	}
}
