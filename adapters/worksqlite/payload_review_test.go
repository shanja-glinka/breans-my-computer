package worksqlite

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// reviewLoopState is a work with a review loop of two fix rounds allowed: the original x, its review r1, the first fix f1 and the
// review r2 of the fix.
func reviewLoopState() work.State {
	w := work.Work{
		ID: "w", OwnerID: "o", RepresentativeID: "p1", ConfigRevision: "rev",
		Participants: []work.Participant{{ID: "p1", AgentID: "agent-1"}},
		Limits:       work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 2, MaxReviewRounds: 2},
	}
	item := func(id string) work.Item {
		return work.Item{ID: id, WorkID: "w", AuthorID: "o", LeadID: "p1", State: work.ItemReady, Revision: 1, AcceptedSeq: 1}
	}
	x, r1, f1, r2 := item("x"), item("r1"), item("f1"), item("r2")
	r1.ReviewOf = "x"
	f1.ParentID, f1.FixOf = "x", "x"
	r2.ReviewOf = "f1"
	return work.State{Work: w, Items: []work.Item{x, r1, f1, r2}, NextSeq: 5}
}

// TestReviewLoopIsPushedAdditively checks the payload of the items of a review loop: who they review or fix, the round and the
// limit, and that the original item, which is no part of a loop, carries none of them.
func TestReviewLoopIsPushedAdditively(t *testing.T) {
	s := reviewLoopState()
	sp := changedPayload(work.State{}, false, s)
	byID := map[string]workbridgev1.PayloadItem{}
	for _, it := range sp.Items {
		byID[it.ID] = it
	}
	two := 2
	cases := []struct {
		id, reviewOf, fixOf string
		round               int
		limit               *int
	}{
		{"x", "", "", 0, nil}, {"r1", "x", "", 1, &two}, {"f1", "", "x", 1, &two}, {"r2", "f1", "", 2, &two},
	}
	for _, c := range cases {
		it := byID[c.id]
		if it.ReviewOf != c.reviewOf || it.FixOf != c.fixOf || it.ReviewRound != c.round || !sameLimit(it.MaxReviewRounds, c.limit) {
			t.Fatalf("item %s = reviewOf %q fixOf %q round %d limit %v, want %+v", c.id, it.ReviewOf, it.FixOf, it.ReviewRound, it.MaxReviewRounds, c)
		}
	}
	raw, err := encodeChanges(sp)
	if err != nil {
		t.Fatal(err)
	}
	// The original item's bytes name none of the new members, so an item outside a loop encodes as it did.
	var items struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatal(err)
	}
	if first := string(items.Items[0]); strings.Contains(first, "reviewOf") || strings.Contains(first, "fixOf") || strings.Contains(first, "reviewRound") || strings.Contains(first, "maxReviewRounds") {
		t.Fatalf("the original item names the loop: %s", first)
	}
}

// TestReviewLoopIsInTheBaselineSnapshot checks that a snapshot of the work names the loop of its items as an event does.
func TestReviewLoopIsInTheBaselineSnapshot(t *testing.T) {
	chunks, err := snapshotChunks(reviewLoopState())
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, c := range chunks {
		all.Write(c)
	}
	for _, want := range []string{`"reviewOf":"x"`, `"fixOf":"x"`, `"reviewRound":2`, `"maxReviewRounds":2`} {
		if !strings.Contains(all.String(), want) {
			t.Fatalf("snapshot lacks %s: %s", want, all.String())
		}
	}
}

// TestAPayloadBeforeTheReviewLoopDecodesAsAbsent checks the old bytes of an item: no member of the loop, which a reader takes as
// not reported.
func TestAPayloadBeforeTheReviewLoopDecodesAsAbsent(t *testing.T) {
	old := `{"id":"i1","position":0,"authorId":"o","leadId":"p1","assigneeId":"p1","addressedTo":"p1","parentId":"","dependsOn":[],` +
		`"sourceMessageId":"m1","handoverTo":"","state":"running","waitReason":"","failureReason":"","revision":3,"acceptedSeq":1,"generation":1,"attempts":0}`
	var it workbridgev1.PayloadItem
	if err := json.Unmarshal([]byte(old), &it); err != nil {
		t.Fatal(err)
	}
	if it.ReviewOf != "" || it.FixOf != "" || it.ReviewRound != 0 || it.MaxReviewRounds != nil {
		t.Fatalf("item = %+v", it)
	}
}

// sameLimit reports whether two reported limits are the same: both absent, or both reported with one value.
func sameLimit(a, b *int) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

// TestAReportedLimitOfZeroIsPushed checks that a work that allows no fix round reports its limit as 0 on the items of a review
// loop and not as an absent member, and that the original item, which is no part of a loop, still names nothing.
func TestAReportedLimitOfZeroIsPushed(t *testing.T) {
	s := reviewLoopState()
	s.Work.Limits.MaxReviewRounds = 0
	sp := changedPayload(work.State{}, false, s)
	for _, it := range sp.Items {
		switch it.ID {
		case "x":
			if it.MaxReviewRounds != nil || it.ReviewRound != 0 {
				t.Fatalf("original item = %+v, want no loop members", it)
			}
		default:
			if it.MaxReviewRounds == nil || *it.MaxReviewRounds != 0 || it.ReviewRound == 0 {
				t.Fatalf("item %s = %+v, want a round and a reported limit of 0", it.ID, it)
			}
		}
	}
	raw, err := encodeChanges(sp)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(raw), `"maxReviewRounds":0`); got != 3 {
		t.Fatalf("payload names a limit of 0 %d times, want 3: %s", got, raw)
	}
}
