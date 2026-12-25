package worksqlite_test

import (
	"context"
	"testing"
)

// TestResourcesFlagIsSetByItsOwnStatement (IMPL-071, D-143): SetResources records that Core announced work_resources_v1 for the work, which makes the
// schema of its cooperator coop2; a repeat changes nothing, a call without a work is refused, and it survives a reopen of the database.
func TestResourcesFlagIsSetByItsOwnStatement(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	registerSample(t, store)
	if st, _ := store.Load(ctx, workID); st.Work.Resources {
		t.Fatal("a new work has the resources of Core")
	}
	for range 2 {
		if err := store.SetResources(ctx, workID); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetResources(ctx, ""); err == nil {
		t.Fatal("SetResources without a work id")
	}
	closeStore(t, store)
	reopened := openStore(t, dir)
	defer closeStore(t, reopened)
	if st, _ := reopened.Load(ctx, workID); !st.Work.Resources {
		t.Fatal("the announcement did not survive")
	}
}
