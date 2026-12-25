package worksqlite

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// queueState is a work with one task posted to the role "builder" since 5000 ms (q) and one ordinary ready task (x).
func queueState() work.State {
	w := work.Work{
		ID: "w", OwnerID: "o", RepresentativeID: "p1", ConfigRevision: "rev",
		Participants: []work.Participant{{ID: "p1", AgentID: "agent-1", Roles: []string{"builder"}}},
		Limits:       work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 2, MaxReviewRounds: 2},
	}
	item := func(id string) work.Item {
		return work.Item{ID: id, WorkID: "w", AuthorID: "o", LeadID: "p1", State: work.ItemReady, Revision: 1, AcceptedSeq: 1}
	}
	x, q := item("x"), item("q")
	q.State, q.Role, q.QueueRole, q.QueuedAtMs = work.ItemAccepted, "builder", "builder", 5_000
	return work.State{Work: w, Items: []work.Item{x, q}, NextSeq: 3}
}

// TestQueuedTaskIsPushedAdditively checks that a task waiting in the queue of a role names the role and the time it began to wait
// (IMPL-070, D-126), and that an item outside a queue names neither, so it encodes as it did before the queue.
func TestQueuedTaskIsPushedAdditively(t *testing.T) {
	sp := changedPayload(work.State{}, false, queueState())
	byID := map[string]workbridgev1.PayloadItem{}
	for _, it := range sp.Items {
		byID[it.ID] = it
	}
	if q := byID["q"]; q.QueueRole != "builder" || q.QueuedAtMs != 5_000 {
		t.Fatalf("queued item = queueRole %q queuedAtMs %d, want builder 5000", q.QueueRole, q.QueuedAtMs)
	}
	if x := byID["x"]; x.QueueRole != "" || x.QueuedAtMs != 0 {
		t.Fatalf("item outside a queue = queueRole %q queuedAtMs %d", x.QueueRole, x.QueuedAtMs)
	}
	raw, err := encodeChanges(sp)
	if err != nil {
		t.Fatal(err)
	}
	var items struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatal(err)
	}
	for _, it := range items.Items {
		named := strings.Contains(string(it), `"queueRole"`) || strings.Contains(string(it), `"queuedAtMs"`)
		if isQueued := strings.Contains(string(it), `"id":"q"`); named != isQueued {
			t.Fatalf("queue mark named = %v for %s", named, it)
		}
	}
}

// TestQueuedTaskIsInTheBaselineSnapshot checks that a snapshot of the work names the queue mark as an event does.
func TestQueuedTaskIsInTheBaselineSnapshot(t *testing.T) {
	chunks, err := snapshotChunks(queueState())
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, c := range chunks {
		all.Write(c)
	}
	for _, want := range []string{`"queueRole":"builder"`, `"queuedAtMs":5000`} {
		if !strings.Contains(all.String(), want) {
			t.Fatalf("snapshot lacks %s: %s", want, all.String())
		}
	}
}

// TestAPayloadBeforeTheQueueDecodesAsNotQueued checks the bytes of an item of a computer before the queue (release 25): no queue
// mark, which Core reads as an item that is not in a queue.
func TestAPayloadBeforeTheQueueDecodesAsNotQueued(t *testing.T) {
	old := `{"id":"i1","position":0,"authorId":"o","leadId":"p1","assigneeId":"p1","addressedTo":"p1","parentId":"","dependsOn":[],` +
		`"sourceMessageId":"m1","handoverTo":"","state":"running","waitReason":"","failureReason":"","revision":3,"acceptedSeq":1,"generation":1,"attempts":0}`
	var it workbridgev1.PayloadItem
	if err := json.Unmarshal([]byte(old), &it); err != nil {
		t.Fatal(err)
	}
	if it.QueueRole != "" || it.QueuedAtMs != 0 {
		t.Fatalf("item = %+v", it)
	}
}
