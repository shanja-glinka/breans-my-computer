package workruntime

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestReconcileHappenedOfAReviewedRoleCreatesOneReview checks that the owner's finding "happened" on the unknown effect of
// an attempt whose role has a reviewer creates the review item through the real command path, which the CLI, the socket
// and the site commands share, with an id derived from the command; the same command again creates no second review.
func TestReconcileHappenedOfAReviewedRoleCreatesOneReview(t *testing.T) {
	r := newRig()
	r.registerRoles(t)
	r.send(t, "c1", "item-1", "dev", "build the feature")
	r.run(t)
	exec := r.execOf(t, "item-1")
	if _, err := r.results.Execute(context.Background(), ResultRequest{
		WorkID: testWorkID, Report: workstate.ExecutionReport{ExecutionRequestID: exec, Status: workstate.ExecutionUnknownEffect, Reason: "outcome_unknown"},
	}); err != nil {
		t.Fatalf("unknown effect: %v", err)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemWaiting || it.WaitReason != work.WaitExecutor {
		t.Fatalf("item-1 is %s/%s, want waiting for the executor", it.State, it.WaitReason)
	}

	in := work.ReconcileInput{ItemID: "item-1", ExecutionRequestID: exec, Finding: work.FindingHappened, Text: "done by hand", Evidence: []string{"diff checked"}}
	res, err := r.command(t, "reconcile-1", "owner", threadcore.OriginHuman, in)
	if err != nil || !res.Receipt.Applied {
		t.Fatalf("reconcile: applied=%v err=%v", res.Receipt.Applied, err)
	}
	reviews := itemsWhere(r.st.states[testWorkID], func(it work.Item) bool { return it.ReviewOf == "item-1" })
	if len(reviews) != 1 || reviews[0].AssigneeID != "rev" || reviews[0].Role != "reviewer" {
		t.Fatalf("review items = %+v, want one for the reviewer", reviews)
	}
	if it := r.item(t, "item-1"); it.State != work.ItemSubmitted {
		t.Fatalf("item-1 is %s, want submitted", it.State)
	}

	again, err := r.command(t, "reconcile-1", "owner", threadcore.OriginHuman, in)
	if err != nil || !again.Receipt.Replayed {
		t.Fatalf("repeat: replayed=%v err=%v", again.Receipt.Replayed, err)
	}
	if n := len(itemsWhere(r.st.states[testWorkID], func(it work.Item) bool { return it.ReviewOf == "item-1" })); n != 1 {
		t.Fatalf("%d review items after the repeat, want 1", n)
	}
}
