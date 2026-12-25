package worksqlite

import (
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// legacyPair returns a registered state without roles and the next state after one attempt started, the shape of
// every work written before IMPL-067 B4.
func legacyPair() (prev, next work.State) {
	w := work.Work{
		ID: "w", OwnerID: "o", RepresentativeID: "p1", ConfigRevision: "rev",
		Participants: []work.Participant{{ID: "p1", AgentID: "agent-1"}},
		Limits:       work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 2},
	}
	item := work.Item{
		ID: "i1", WorkID: "w", AuthorID: "o", LeadID: "p1", AssigneeID: "p1", AddressedTo: "p1", Goal: "do it",
		SourceMessageID: "m1", State: work.ItemReady, Revision: 2, AcceptedSeq: 1,
	}
	prev = work.State{Work: w, Items: []work.Item{item}, NextSeq: 3}
	started := item
	started.State, started.Revision, started.Generation = work.ItemRunning, 3, 1
	next = work.State{
		Work: w, Items: []work.Item{started}, NextSeq: 4,
		Attempts: []work.Attempt{{ID: "a1", ItemID: "i1", Generation: 1, ExecutionRequestID: "ex-1", ParticipantID: "p1"}},
	}
	return prev, next
}

// TestLegacyPayloadBytesAreUnchanged pins the exact bytes of the journal payload of a work without roles. The new
// fields of an item are omitted when empty and the role policy is not part of the work entity, so the events and the
// digests of existing works stay as they were (IMPL-067 B4 contract, "events and fingerprints do not change").
func TestLegacyPayloadBytesAreUnchanged(t *testing.T) {
	prev, next := legacyPair()
	got, err := encodeChanges(changedPayload(prev, true, next))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	const want = `{"items":[{"id":"i1","position":0,"authorId":"o","leadId":"p1","assigneeId":"p1","addressedTo":"p1","parentId":"",` +
		`"dependsOn":[],"sourceMessageId":"m1","handoverTo":"","state":"running","waitReason":"","failureReason":"","revision":3,` +
		`"acceptedSeq":1,"generation":1,"attempts":0}],` +
		`"attempts":[{"id":"a1","itemId":"i1","generation":1,"executionRequestId":"ex-1","participantId":"p1","outcome":""}],` +
		`"messages":[],"questions":[]}`
	if string(got) != want {
		t.Fatalf("payload bytes changed:\n got %s\nwant %s", got, want)
	}

	registered, err := encodeChanges(changedPayload(work.State{}, false, prev))
	if err != nil {
		t.Fatalf("encode registration: %v", err)
	}
	wantRegistered := `{"work":{"id":"w","ownerId":"o","representativeId":"p1","configRevision":"rev","maxParallelPerParticipant":1,` +
		`"maxAttempts":2,"participants":[{"id":"p1","agentId":"agent-1"}]},` +
		`"items":[{"id":"i1","position":0,"authorId":"o","leadId":"p1","assigneeId":"p1","addressedTo":"p1","parentId":"",` +
		`"dependsOn":[],"sourceMessageId":"m1","handoverTo":"","state":"ready","waitReason":"","failureReason":"","revision":2,` +
		`"acceptedSeq":1,"generation":0,"attempts":0,"goal":{"text":"do it","truncated":false,"size":5,` +
		`"sha256":"` + digestOf("do it") + `"}}],"attempts":[],"messages":[],"questions":[]}`
	if string(registered) != wantRegistered {
		t.Fatalf("registration payload bytes changed:\n got %s\nwant %s", registered, wantRegistered)
	}
}

// TestRolesReachThePayloadOnlyThroughTheItem checks that a work with roles encodes the same work entity as one
// without them, and that the role and the wait detail of an item appear as the last fields of the item.
func TestRolesReachThePayloadOnlyThroughTheItem(t *testing.T) {
	prev, next := legacyPair()
	plain, err := encodeChanges(changedPayload(work.State{}, false, prev))
	if err != nil {
		t.Fatal(err)
	}
	roled := prev
	roled.Work.Participants = []work.Participant{{ID: "p1", AgentID: "agent-1", Roles: []string{"worker"}, DefaultRole: "worker"}}
	roled.Work.Roles = []work.RoleSpec{{Key: "worker", ReviewBy: "reviewer"}}
	roled.Work.Limits.MaxReviewRounds = 2
	withRoles, err := encodeChanges(changedPayload(work.State{}, false, roled))
	if err != nil {
		t.Fatal(err)
	}
	workPart := func(b []byte) string {
		s := string(b)
		before, _, _ := strings.Cut(s, `"items"`)
		return before
	}
	if workPart(plain) != workPart(withRoles) {
		t.Fatalf("the work entity depends on roles:\n%s\n%s", workPart(plain), workPart(withRoles))
	}

	// Only the roles of the configuration change: no work entity is written.
	changed := prev
	changed.Work.Participants = roled.Work.Participants
	if sp := changedPayload(prev, true, changed); sp.Work != nil {
		t.Fatalf("a change of only the roles wrote the work entity: %+v", sp.Work)
	}

	next.Items[0].Role = "worker"
	next.Items[0].State = work.ItemWaiting
	next.Items[0].WaitReason = work.WaitReview
	next.Items[0].WaitDetail = work.WaitDetailReviewExhausted
	got, err := encodeChanges(changedPayload(prev, true, next))
	if err != nil {
		t.Fatal(err)
	}
	if want := `"attempts":0,"role":"worker","waitDetail":"review_exhausted"}`; !strings.Contains(string(got), want) {
		t.Fatalf("payload %s lacks %s", got, want)
	}
}

// TestFixApprovalReachesThePayloadThroughTheTwoItems checks the projection of the event "fix_approved": the original item
// leaves its wait and becomes submitted for the owner, and the fix becomes done. Both items are in the payload with their
// new state and revision, and the result of the fix is the one already projected with its attempt.
func TestFixApprovalReachesThePayloadThroughTheTwoItems(t *testing.T) {
	w := work.Work{
		ID: "w", OwnerID: "o", RepresentativeID: "p1", ConfigRevision: "rev",
		Participants: []work.Participant{{ID: "p1", AgentID: "agent-1"}},
		Limits:       work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 2},
	}
	root := work.Item{
		ID: "i1", WorkID: "w", AuthorID: "o", LeadID: "p1", AssigneeID: "p1", Goal: "do it", State: work.ItemWaiting,
		WaitReason: work.WaitDependency, DependsOn: []string{"fix-1"}, Revision: 5, Role: "worker",
	}
	fix := work.Item{
		ID: "fix-1", WorkID: "w", AuthorID: "o", LeadID: "p1", AssigneeID: "p1", ParentID: "i1", FixOf: "i1", Goal: "fix it",
		State: work.ItemSubmitted, Revision: 3, Role: "worker",
	}
	prev := work.State{Work: w, Items: []work.Item{root, fix}, NextSeq: 9}
	next := prev
	next.Items = []work.Item{root, fix}
	next.Items[0].State, next.Items[0].WaitReason, next.Items[0].DependsOn, next.Items[0].Revision = work.ItemSubmitted, "", nil, 6
	next.Items[1].State, next.Items[1].Revision = work.ItemDone, 4
	sp := changedPayload(prev, true, next)
	if sp.Work != nil || len(sp.Items) != 2 {
		t.Fatalf("payload = %+v, want the two items and no work entity", sp)
	}
	got, err := encodeChanges(sp)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"id":"i1"`, `"state":"submitted","waitReason":""`, `"revision":6`, `"id":"fix-1"`, `"state":"done"`, `"revision":4`} {
		if !strings.Contains(string(got), want) {
			t.Fatalf("payload %s lacks %s", got, want)
		}
	}
}
