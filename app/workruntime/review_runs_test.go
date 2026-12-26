package workruntime

import (
	"context"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/projectjobs"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type reviewMemoryStore struct{ *memStore }

func (reviewMemoryStore) ProjectMemoryEnabled(context.Context, string) bool { return true }

func (s reviewMemoryStore) Apply(ctx context.Context, id, commandID, fp string, fn workstate.Transition) (workstate.Receipt, work.State, error) {
	if read, ok := workstate.ProjectReadFor(ctx, id); ok {
		read.Receive(work.ProjectMemoryInput{OwnerID: "owner", NowMs: read.NowMs})
	}
	return s.memStore.Apply(ctx, id, commandID, fp, fn)
}

func TestReviewKeepsFailedThenPassedProjectRun(t *testing.T) {
	clock := &stepClock{now: time.Unix(1000, 0)}
	store, err := projectjobs.OpenStore(t.TempDir(), clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	journal := &projectjobs.Service{Store: store}
	r := newRig()
	r.registerRoles(t)
	// Core advertises the cooperation protocol even when no cooperator joins the team.
	// Only that protocol timestamps attempts, so the journal can place the failure before the fix.
	st := r.st.states[testWorkID]
	st.Work.Coop = true
	r.st.states[testWorkID] = st
	r.sched.WithClock(clock)
	r.results = NewRecordResult(reviewMemoryStore{r.st}).WithClock(clock).WithProjectJournal(telegramWriteAudience{personal: true}, journal)
	r.send(t, "start", "part", "dev", "build the feature")
	report := func(id string, a workbridgev1.Action) {
		t.Helper()
		if _, err := r.report(t, r.execOf(t, id), action(t, a)); err != nil {
			t.Fatal(err)
		}
	}
	run := func(id string, code int) {
		t.Helper()
		job, err := journal.Submit(t.Context(), projectjobs.Request{
			Kind: projectjobs.KindRun, Folder: "/project", Script: "test", Dir: "web", Work: testWorkID, ItemID: id, ExecutionID: r.execOf(t, id),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Update(job.Request.ID, func(st *projectjobs.State) bool {
			st.Status, st.EndedAt, st.ExitCode = projectjobs.StatusDone, clock.Now(), code
			return true
		}); err != nil {
			t.Fatal(err)
		}
	}
	review := func(id string) string {
		t.Helper()
		items := itemsWhere(r.st.states[testWorkID], func(it work.Item) bool { return it.ReviewOf == id })
		if len(items) != 1 {
			t.Fatalf("reviews of %q: %+v", id, items)
		}
		return items[0].ID
	}
	r.run(t)
	report("part", workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "first version"})
	r.run(t)
	first := review("part")
	run(first, 1)
	report(first, workbridgev1.Action{Action: workbridgev1.ActionReviewVerdict, Verdict: workbridgev1.VerdictChangesRequested, Remarks: "test failed"})
	clock.now = clock.now.Add(time.Second)
	r.run(t)
	fixes := itemsWhere(r.st.states[testWorkID], func(it work.Item) bool { return it.FixOf == "part" })
	if len(fixes) != 1 {
		t.Fatalf("fixes: %+v", fixes)
	}
	fix := fixes[0].ID
	report(fix, workbridgev1.Action{Action: workbridgev1.ActionSubmit, Text: "fixed"})
	clock.now = clock.now.Add(time.Second)
	r.run(t)
	last := review(fix)
	run(last, 0)
	report(last, workbridgev1.Action{Action: workbridgev1.ActionReviewVerdict, Verdict: workbridgev1.VerdictApproved})
	if got := r.st.states[testWorkID].Decisions; len(got) != 1 || got[0].Basis != work.BasisCheck || got[0].Quote != "test" {
		t.Fatalf("condition after approval: %+v", got)
	}
	// Each review is a distinct item. A successful rerun on the fix must not
	// erase the failed check on the original submission from the journal.
	if got := runFacts(journal, testWorkID); len(got) != 2 ||
		got[0].ItemID != last || got[0].ExitCode != 0 ||
		got[1].ItemID != first || got[1].ExitCode != 1 ||
		got[0].AtMs <= got[1].AtMs {
		t.Fatalf("participant summary: %+v", got)
	}
}
