package projectjobs

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The facts for the participants: the last run of each name, folder and window, by whom and how it ended; nothing of another work, nothing that
// has not ended, no path of the computer and no output.
func TestRunsOfKeepsTheLastRunOfEachSubject(t *testing.T) {
	now := time.UnixMilli(1_000)
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs"), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{Store: store}
	add := func(r Request, status Status, out Outcome) {
		t.Helper()
		now = now.Add(time.Second)
		if r.Work == "" {
			r.Work = "w1"
		}
		r.Folder = "/secret/copy"
		job, err := service.Submit(context.Background(), r)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Update(job.Request.ID, func(st *State) bool {
			st.Status, st.Outcome, st.EndedAt = status, out, now
			return true
		}); err != nil {
			t.Fatal(err)
		}
	}
	page := &PageSeen{Title: "Clinic", Text: "Book", URL: "http://127.0.0.1:3000/", Console: []string{"error"}, Steps: []StepSeen{{OK: true}, {Note: "no button"}}}
	add(Request{Kind: KindRun, Script: "test"}, StatusDone, Outcome{ExitCode: 3}) // legacy history without an item
	add(Request{Kind: KindRun, Script: "test", Write: true, Participant: "maker", ExecutionID: "e1", ItemID: "build"}, StatusDone, Outcome{ExitCode: 1, Detail: "stack /secret"})
	add(Request{Kind: KindRun, Script: "test", Participant: "checker", ExecutionID: "early", ItemID: "review"}, StatusDone, Outcome{ExitCode: 2})
	add(Request{Kind: KindRun, Script: "test", Dir: ".", Participant: "checker", ExecutionID: "e2", ItemID: "review"}, StatusDone, Outcome{Tree: "t"})
	add(Request{Kind: KindRun, Script: "test", Dir: "web", Write: true}, StatusDone, Outcome{ExitCode: -1, TimedOut: true})
	add(Request{Kind: KindCheck}, StatusFailed, Outcome{Reason: ReasonInterrupted})
	add(Request{Kind: KindLook, Script: "dev", Page: &Page{}}, StatusDone, Outcome{Page: page})
	add(Request{Kind: KindLook, Script: "dev", Page: &Page{Width: 390}}, StatusDone, Outcome{Page: page})
	add(Request{Kind: KindPrepare}, StatusDone, Outcome{})
	add(Request{Kind: KindRun, Script: "lint"}, StatusRunning, Outcome{})
	add(Request{Kind: KindRun, Script: "lint"}, StatusCancelled, Outcome{})
	add(Request{Kind: KindRun, Script: "test", Work: "w2"}, StatusDone, Outcome{ExitCode: 9})

	got, err := service.RunsOf("w1", 10)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(got)
	if len(got) != 7 || strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "127.0.0.1") {
		t.Fatalf("%s", raw)
	}
	if phone := got[0]; phone.Kind != "look" || phone.Page.Width != 390 || phone.Page.ConsoleErrors != 1 || phone.Page.FailedSteps != 1 || !phone.ByChecker {
		t.Errorf("the phone: %+v", phone)
	}
	if wide := got[1]; wide.Page.Width != defaultPageWidth {
		t.Errorf("the wide window: %+v", wide.Page)
	}
	if check := got[2]; check.Kind != "check" || check.Reason != ReasonInterrupted {
		t.Errorf("the check: %+v", check)
	}
	if web := got[3]; web.Dir != "web" || !web.TimedOut || web.ByChecker {
		t.Errorf("the run of web: %+v", web)
	}
	if test := got[4]; test.ExitCode != 0 || !test.ByChecker || test.ParticipantID != "checker" || test.AttemptID != "e2" || test.ItemID != "review" || test.Tree != "t" {
		t.Errorf("the last run of test: %+v", test)
	}
	if build := got[5]; build.ItemID != "build" || build.ExitCode != 1 || build.AttemptID != "e1" || build.ByChecker {
		t.Errorf("another item's run replaced the build: %+v", build)
	}
	if legacy := got[6]; legacy.ItemID != "" || legacy.ExitCode != 3 {
		t.Errorf("legacy history was attributed to a current item: %+v", legacy)
	}
	if few, err := service.RunsOf("w1", 2); err != nil || len(few) != 2 {
		t.Errorf("limit: %+v, %v", few, err)
	}
	if none, err := service.RunsOf("w3", 2); err != nil || none == nil || len(none) != 0 {
		t.Errorf("a work that ran nothing: %+v, %v", none, err)
	}
}
