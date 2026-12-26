package workruntime

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type resultBook struct {
	workstate.ResourceBook
	state work.State
}

func (b *resultBook) Load(context.Context, string) (work.State, error) { return b.state, nil }

func (b *resultBook) Apply(_ context.Context, _, _, _ string, fn workstate.Transition) (workstate.Receipt, work.State, error) {
	next, _, _, err := fn(b.state)
	b.state = next
	return workstate.Receipt{}, next, err
}

type resultGit struct {
	workstate.ResultGit
	version string
}

func (g *resultGit) ResultMark(context.Context, workstate.ResultPlace) (string, error) {
	return "same branch", nil
}

func (g *resultGit) Result(context.Context, workstate.ResultPlace) (workstate.ResultView, error) {
	return workstate.ResultView{Version: g.version, State: work.ResultReady}, nil
}

// TestResultShotDoesNotHoldCompletion changes the page between deliveries and stalls the browser on the new version.
func TestResultShotDoesNotHoldCompletion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		plan := PlanBox(filepath.Join(t.TempDir(), "site"), testWorkID)
		if err := os.MkdirAll(plan.Path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(plan.Path, "index.html"), []byte("home"), 0o600); err != nil {
			t.Fatal(err)
		}
		book := &resultBook{state: work.State{
			Work: testWork(), NextSeq: 1, Items: []work.Item{{ID: "page", State: work.ItemDone}},
			Resource: &work.Resource{State: work.ResourceActive, Facts: work.BoxFacts{Path: plan.Path, Branch: plan.Branch}},
		}}
		store, err := projectjobs.OpenStore(t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		var pngData bytes.Buffer
		if err := png.Encode(&pngData, image.NewRGBA(image.Rect(0, 0, 390, 200))); err != nil {
			t.Fatal(err)
		}
		git := &resultGit{version: "first"}
		tree := "dark"
		jobs := &projectjobs.Service{Store: store, Tree: func(context.Context, string) string { return tree }}
		look, err := jobs.Submit(ctx, projectjobs.Request{Work: testWorkID, Kind: projectjobs.KindLook, Page: &projectjobs.Page{}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Update(look.Request.ID, func(st *projectjobs.State) bool {
			st.Status, st.Tree, st.Page = projectjobs.StatusDone, tree, &projectjobs.PageSeen{}
			return true
		}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(store.Files(look.Request.ID).Cover, pngData.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}

		calls := 0
		resume := make(chan struct{})
		jobs.Cover = func(ctx context.Context, folder, file string) error {
			calls++
			if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 30*time.Second || folder != plan.Path {
				t.Errorf("unexpected deadline or copy: %v %q", deadline, folder)
			}
			select {
			case <-resume:
				return os.WriteFile(file, pngData.Bytes(), 0o600)
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		results := NewWorkResults(NewBoxResources(book, nil, &seqIDs{}, nil, nil), git, jobs, nil, nil)
		refresh := func() {
			if err := results.refresh(ctx, testWorkID, false); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}
		refresh()
		if !book.state.Resource.Result.Shot || calls != 0 {
			t.Fatal("the available picture was not used")
		}
		tree, git.version = "light", "second"
		if _, word, err := results.Shot(ctx, testWorkID); err != nil || word != ReasonShotMissing {
			t.Fatalf("the old card returned a picture after the files changed: %q, %v", word, err)
		}
		book.state.NextSeq++
		refresh()
		book.state.NextSeq++
		refresh()
		if r := book.state.Resource.Result; r.Version != "second" || !r.Page || r.Shot || calls != 1 {
			t.Fatalf("card while loading: %+v, %d calls", r, calls)
		}
		if _, word, err := results.Shot(ctx, testWorkID); err != nil || word != ReasonShotMissing {
			t.Fatalf("the old picture was returned: %q, %v", word, err)
		}
		close(resume)
		synctest.Wait()
		refresh()
		shot, word, err := results.Shot(ctx, testWorkID)
		if err != nil || word != "" || !book.state.Resource.Result.Shot || len(shot.JPEG) == 0 || calls != 1 {
			t.Fatalf("new shot: %q, %v, %d calls", word, err, calls)
		}
	})
}
