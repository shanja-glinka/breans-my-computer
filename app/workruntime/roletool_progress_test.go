package workruntime

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestOwnerProgressStartIsPublishedOncePerAssignment(t *testing.T) {
	first := work.Attempt{ItemID: "assignment", ExecutionRequestID: "first"}
	retry := work.Attempt{ItemID: first.ItemID, ExecutionRequestID: "retry"}
	separate := work.Attempt{ItemID: "separate", ExecutionRequestID: "separate-attempt"}
	state := work.State{Attempts: []work.Attempt{first, retry, separate}}

	migrated := workids.Derived(work.OwnerProgressIDPrefix, first.ExecutionRequestID+":start")
	stable, found := ownerProgressMessageID(state, first, "start")
	if found || stable == migrated {
		t.Fatal("a new start must be identified by the assignment")
	}
	for _, priorID := range []string{migrated, stable} {
		state.PeerMessages = []work.PeerMessage{{ID: priorID, ItemID: first.ItemID}}
		if got, found := ownerProgressMessageID(state, retry, "start"); !found || got != priorID {
			t.Fatalf("the continued assignment would publish a duplicate start: %q, %t", got, found)
		}
		if _, found := ownerProgressMessageID(state, separate, "start"); found {
			t.Fatal("an independent assignment lost its own start")
		}
		if _, found := ownerProgressMessageID(state, retry, "update"); found {
			t.Fatal("the previous start suppressed a real update")
		}
	}
}
