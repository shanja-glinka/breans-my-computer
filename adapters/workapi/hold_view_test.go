package workapi

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestHeldAttemptReasonComesFromTheState checks that the reason an attempt is held shows in the view of a running item
// read from the state alone, without the in-memory notes, and that a note never replaces it.
func TestHeldAttemptReasonComesFromTheState(t *testing.T) {
	const detail = "capability_missing:mcp:devops:cron.list"
	it := work.Item{ID: "i1", State: work.ItemRunning, WaitDetail: detail, Generation: 1}
	view := itemView(it, 1, 0)
	if view.State != string(work.ItemRunning) || view.WaitReason != "" || view.WaitDetail != detail {
		t.Fatalf("view = %+v, want running with the detail from the state", view)
	}
	st := work.State{Items: []work.Item{it}, Attempts: []work.Attempt{{ItemID: "i1", Generation: 1, ExecutionRequestID: "ex-1"}}}
	items := []workv1.Item{view}
	withExecutorNotes(items, st, nil)
	notes := workruntime.NewNotes()
	notes.Set("ex-1", "capability_missing:workspace.write")
	withExecutorNotes(items, st, notes)
	if items[0].WaitDetail != detail {
		t.Fatalf("detail after the notes = %q, want the one of the state", items[0].WaitDetail)
	}
}
