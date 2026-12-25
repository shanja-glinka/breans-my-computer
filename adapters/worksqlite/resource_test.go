package worksqlite

import (
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestResourceIsPublishedWithoutPathsAndOnlyWhenItChanged: a transition that changes the resource carries it, the paths stay on the computer,
// and a transition that leaves it alone does not repeat it.
func TestResourceIsPublishedWithoutPathsAndOnlyWhenItChanged(t *testing.T) {
	prev, next := legacyPair()
	next.Resource = &work.Resource{
		Kind: work.ResourceBox, Generation: 2, State: work.ResourceReleasing, Blocked: work.BlockPathTaken,
		Facts: work.BoxFacts{Path: "/home/owner/.breans-boxes/p-1", GitDir: "/home/owner/p/.git/worktrees/p-1", Branch: "box/p-1", BaseCommit: "abc123", RepoIno: 77},
		Last:  work.ResourceOperation{ID: "op1", Kind: work.ResourceOpRelease, Outcome: work.ResourceOutcomePending},
	}
	raw, err := encodeChanges(changedPayload(prev, true, next))
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, want := range []string{`"resource":{`, `"state":"releasing"`, `"branch":"box/p-1"`, `"blocked":"path_taken"`, `"opId":"op1"`, `"opOutcome":"pending"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("payload lacks %s:\n%s", want, s)
		}
	}
	if strings.Contains(s, ".breans-boxes") || strings.Contains(s, "/home/owner") || strings.Contains(s, "worktrees") {
		t.Fatalf("a path left the computer:\n%s", s)
	}
	later := next
	later.NextSeq++
	raw, err = encodeChanges(changedPayload(next, true, later))
	if err != nil || strings.Contains(string(raw), "resource") {
		t.Fatalf("an unchanged resource is repeated (%v):\n%s", err, raw)
	}
	chunks, err := snapshotChunks(next)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range chunks {
		found = found || strings.Contains(string(c), `"resource":{`)
	}
	if !found {
		t.Fatal("the snapshot of a work carries its resource")
	}
}
