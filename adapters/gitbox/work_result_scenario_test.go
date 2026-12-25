package gitbox_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// siteLink hands the scenario of the commands one command at a time and keeps its answer.
type siteLink struct {
	workstate.Projector
	next workstate.SiteCommand
	ack  workstate.CommandAck
}

func (l *siteLink) PollCommands(context.Context, int) ([]workstate.SiteCommand, error) {
	return []workstate.SiteCommand{l.next}, nil
}

func (l *siteLink) AckCommand(_ context.Context, ack workstate.CommandAck) error {
	l.ack = ack
	return nil
}

type openedPaths struct{ paths []string }

func (o *openedPaths) Open(_ context.Context, path string) error {
	o.paths = append(o.paths, path)
	return nil
}

// TestTheOwnerTakesTheResultOfAFinishedTeam (D-224 items 5 and 6) goes through the store, the commands of the site and the real git: nothing before the
// team has finished, a refusal that names the unsaved file and changes nothing, one transfer however often the press comes, also after a restart.
func TestTheOwnerTakesTheResultOfAFinishedTeam(t *testing.T) {
	s := newScen(t, work.Item{ID: "i1", State: work.ItemReady, Goal: "g"})
	ctx := t.Context()
	box := workruntime.PlanBox(s.repo, scenWork)
	git(t, s.repo, "worktree", "add", "-q", "-b", box.Branch, box.Path)
	if err := s.store.SetFolder(ctx, scenWork, box.Path, "write"); err != nil {
		t.Fatal(err)
	}
	if err := s.uc.EnsureRecorded(ctx, scenWork); err != nil {
		t.Fatal(err)
	}
	write := func(dir, name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(box.Path, "a.txt", "team")
	write(box.Path, "index.html", "<p>site</p>")

	desktop := &openedPaths{}
	link := &siteLink{}
	var results *workruntime.WorkResults
	var site *workruntime.SiteCommands
	start := func() {
		results = workruntime.NewWorkResults(s.uc, s.g, nil, desktop, nil)
		site = workruntime.NewSiteCommands(s.store, s.store, link).WithResources(s.uc).WithResults(results)
	}
	start()
	refresh := func() work.BoxResult {
		t.Helper()
		if err := results.Refresh(ctx, true); err != nil {
			t.Fatal(err)
		}
		return s.state(t).Resource.Result
	}
	press := func(id, op string, args any) workstate.CommandAck {
		t.Helper()
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		link.next = workstate.SiteCommand{CommandID: id, WorkID: scenWork, Op: op, Args: raw, DeliveryCount: 1}
		if _, err := site.Execute(ctx, 1); err != nil {
			t.Fatal(err)
		}
		return link.ack
	}
	if r := refresh(); r != (work.BoxResult{}) {
		t.Fatalf("a result before the team has finished: %+v", r)
	}
	s.edit(t, scenWork, func(st *work.State) { st.Items[0].State = work.ItemDone })
	ready := refresh()
	if ready.State != work.ResultReady || ready.Files != 2 || ready.Folder != filepath.Base(s.repo) || !ready.Page || !ready.CanApply {
		t.Fatalf("ready: %+v", ready)
	}

	write(s.repo, "a.txt", "unsaved")
	version := workbridgev1.ResultArgs{Version: ready.Version}
	if ack := press("c1", workbridgev1.OpApplyResult, version); ack.Outcome != workstate.AckRefused || ack.Code != work.ResultLocalChanges {
		t.Fatalf("over an unsaved file: %+v", ack)
	}
	if r := s.state(t).Resource.Result; r.State != work.ResultBlocked || r.Paths != "a.txt" || !r.CanApply {
		t.Fatalf("the owner is not told what is in the way: %+v", r)
	}
	git(t, s.repo, "checkout", "-q", "--", "a.txt")
	head := git(t, s.repo, "rev-parse", "HEAD")
	if ack := press("c2", workbridgev1.OpApplyResult, version); ack.Outcome != workstate.AckAccepted {
		t.Fatalf("transfer: %+v", ack)
	}
	applied := s.state(t).Resource.Result
	if applied.State != work.ResultApplied || !applied.CanReturn {
		t.Fatalf("applied: %+v", applied)
	}
	start() // the program restarted, and a second device pressed with what it saw
	if ack := press("c3", workbridgev1.OpApplyResult, version); ack.Outcome != workstate.AckAlreadyAccepted {
		t.Fatalf("the second press: %+v", ack)
	}
	if git(t, s.repo, "rev-parse", "HEAD^") != head {
		t.Fatal("the result was transferred twice")
	}
	if ack := press("c4", workbridgev1.OpOpenResult, workbridgev1.OpenResultArgs{Target: workbridgev1.OpenResultPage}); ack.Outcome != workstate.AckAccepted ||
		len(desktop.paths) != 1 || desktop.paths[0] != filepath.Join(s.repo, "index.html") {
		t.Fatalf("open: %+v %v", ack, desktop.paths)
	}

	s.edit(t, scenWork, func(st *work.State) { st.Items[0].State = work.ItemReady })
	if r := refresh(); r.Reason != work.ResultTeamWorking || r.CanReturn {
		t.Fatalf("while the team works again: %+v", r)
	}
	if ack := press("c5", workbridgev1.OpReturnResult, workbridgev1.ResultArgs{Version: applied.Version}); ack.Code != work.ResultTeamWorking {
		t.Fatalf("a return while the team works: %+v", ack)
	}
}
