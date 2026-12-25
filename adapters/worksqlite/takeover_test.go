package worksqlite_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The take-over of a role and the take-over mark of a fix (IMPL-071, D-138) survive the local store: a reload that lost them would
// send a rejected task to the owner where the take-over was due, or read the take-over fix as an ordinary fix.
func TestTakeoverSurvivesAReopen(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	want := queuedState()
	want.Work.Roles = []work.RoleSpec{
		{Key: "builder", ReviewBy: "review", TakeoverBy: "senior"},
		{Key: "review"},
		{Key: "senior", ReviewBy: "review"},
	}
	want.Items = append(want.Items, work.Item{
		ID: "f1", WorkID: workID, AuthorID: "review", AssigneeID: "senior-person", AddressedTo: "senior-person", LeadID: "p1",
		ParentID: queuedItemID, FixOf: queuedItemID, Goal: "Review remarks to address:\nsecond", Role: "senior",
		State: work.ItemReady, Revision: 1, AcceptedSeq: 12, Takeover: true,
	})
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", fixedTransition(want, queuedEvents(), nil)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if n := countRows(t, dir, `SELECT COUNT(*) FROM work_roles WHERE role_key = 'builder' AND takeover_by = 'senior'`); n != 1 {
		t.Fatalf("the take-over role is not in the column (%d rows)", n)
	}
	if n := countRows(t, dir, `SELECT COUNT(*) FROM items WHERE takeover = 1`); n != 1 {
		t.Fatalf("%d rows are take-over fixes, want 1", n)
	}
	closeStore(t, store)

	store = openStore(t, dir)
	defer closeStore(t, store)
	loaded, err := store.Load(ctx, workID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded.Work.Roles, want.Work.Roles) {
		t.Fatalf("roles after a reopen = %+v, want %+v", loaded.Work.Roles, want.Work.Roles)
	}
	fix, ok := loaded.Item("f1")
	if !ok || !fix.Takeover || fix.FixOf != queuedItemID {
		t.Fatalf("take-over fix after a reopen = %+v", fix)
	}
	if queuedItem(t, loaded).Takeover {
		t.Fatal("an ordinary item loaded as a take-over fix")
	}
}
