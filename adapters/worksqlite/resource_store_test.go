package worksqlite_test

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestResourceAndReservesSurviveTheStore(t *testing.T) {
	ctx := t.Context()
	store := openStore(t, dataDir(t))
	st := sampleState()
	st.Resource = &work.Resource{
		Kind: work.ResourceBox, Generation: 3, State: work.ResourceActive, AutoRelease: true, Blocked: work.BlockForeignDirectory,
		Facts: work.BoxFacts{Path: "/p", GitDir: "/g/.git/worktrees/x", Branch: "box/x", BaseCommit: "c1", RepoDev: 1 << 63, RepoIno: 5, DirDev: 6, DirIno: 1<<64 - 1},
		Last:  work.ResourceOperation{ID: "op", Kind: work.ResourceOpOpen, Outcome: work.ResourceOutcomeRefused, Reason: "path_taken"},
	}
	if _, _, err := store.Apply(ctx, workID, "c1", "fp", fixedTransition(st, sampleEvents(), nil)); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load(ctx, workID)
	if err != nil || got.Resource == nil || *got.Resource != *st.Resource {
		t.Fatalf("resource: %+v %v", got.Resource, err)
	}
	if err := store.SetFolder(ctx, workID, "/p", "write"); err != nil {
		t.Fatal(err)
	}
	for _, r := range []workstate.ShellReserve{{ID: "b", Session: "s", Tmux: "t", Generation: 3, State: workstate.ShellReserved, AtMs: 2}, {ID: "a", Session: "s0", Tmux: "t0", State: workstate.ShellLive, AtMs: 1}} {
		if err := store.PutShellReserve(ctx, workID, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.PutShellReserve(ctx, workID, workstate.ShellReserve{ID: "b", State: workstate.ShellUnknown, AtMs: 9}); err != nil {
		t.Fatal(err)
	}
	res, err := store.ShellReserves(ctx, workID)
	if err != nil || len(res) != 2 || res[0].ID != "a" || res[1].State != workstate.ShellUnknown || res[1].Tmux != "t" || res[1].Session != "s" {
		t.Fatalf("reserves: %+v %v", res, err)
	}
	if err := store.DeleteShellReserve(ctx, workID, "a"); err != nil {
		t.Fatal(err)
	}
	if res, _ = store.ShellReserves(ctx, workID); len(res) != 1 {
		t.Fatalf("after delete: %+v", res)
	}
	works, err := store.ResourceWorks(ctx)
	if err != nil || len(works) != 1 || works[0] != workID {
		t.Fatalf("works with a resource: %v %v", works, err)
	}
	g0, _ := store.FolderGeneration(ctx, workID)
	if err := store.BumpFolderGeneration(ctx, workID); err != nil {
		t.Fatal(err)
	}
	if g1, _ := store.FolderGeneration(ctx, workID); g1 != g0+1 {
		t.Fatalf("generation %d -> %d", g0, g1)
	}
}
