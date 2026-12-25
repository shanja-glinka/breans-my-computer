package gitbox_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// askRelease applies the transition of the action release_box of the cooperator the way the report does, under the operation id of this request.
func askRelease(t *testing.T, s *scen, ref string) error {
	t.Helper()
	opID := work.CoopOpPrefix + ref
	_, _, err := s.store.Apply(t.Context(), scenWork, "coop-"+ref, "fp-"+ref, func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return st.AskRelease(work.ResourceInput{CommandRef: opID, Origin: threadcore.OriginSystem, OpID: opID})
	})
	return err
}

// TestTheCooperatorMayAskAndTheComputerReleasesOnlyACleanTrackedCopy: the action takes the same transition as the owner's command, the computer
// carries it out at its next pass, and a copy with anything git does not track ends as refused with needs_owner.
func TestTheCooperatorMayAskAndTheComputerReleasesOnlyACleanTrackedCopy(t *testing.T) {
	s := newScen(t, done("i1"))
	ctx := t.Context()
	if err := s.uc.EnsureRecorded(ctx, scenWork); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(s.box, "node_modules"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.box, "node_modules", "x"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := askRelease(t, s, "one"); err != nil {
		t.Fatal(err)
	}
	if r := s.state(t).Resource; r.State != work.ResourceReleasing || r.Last.Kind != work.ResourceOpRelease || r.Last.Outcome != work.ResourceOutcomePending {
		t.Fatalf("after the action the copy is being released: %+v", r)
	}
	if admits := s.state(t).Resource.AdmitsFolder(); admits {
		t.Fatal("from the action on no move may use the folder")
	}
	if n, err := s.uc.Recover(ctx); err != nil || n != 1 {
		t.Fatalf("recover: %d %v", n, err)
	}
	r := s.state(t).Resource
	if r.State != work.ResourceActive || r.Last.Outcome != work.ResourceOutcomeRefused || r.Last.Reason != work.ReleaseNeedsOwner {
		t.Fatalf("ignored data needs the owner: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(s.box, "node_modules", "x")); err != nil {
		t.Fatalf("nothing was removed: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(s.box, "node_modules")); err != nil {
		t.Fatal(err)
	}
	if err := askRelease(t, s, "two"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.uc.Recover(ctx); err != nil || n != 1 {
		t.Fatalf("recover: %d %v", n, err)
	}
	if r := s.state(t).Resource; r.State != work.ResourceReleased || r.Last.Outcome != work.ResourceOutcomeDone {
		t.Fatalf("a clean tracked copy goes: %+v", r)
	}
	if _, err := os.Stat(s.box); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the directory of the copy is gone: %v", err)
	}
}

// TestTheActionOfTheCooperatorHasTheConditionsOfTheOwnersCommand: an open task refuses it in the state with one code the next turn shows, and a
// neighbour work on the same repository stops it on the computer.
func TestTheActionOfTheCooperatorHasTheConditionsOfTheOwnersCommand(t *testing.T) {
	s := newScen(t, work.Item{ID: "i1", State: work.ItemRunning, Goal: "g"})
	ctx := t.Context()
	if err := s.uc.EnsureRecorded(ctx, scenWork); err != nil {
		t.Fatal(err)
	}
	_, _, _, err := s.state(t).AskRelease(work.ResourceInput{CommandRef: "coop-open", Origin: threadcore.OriginSystem, OpID: work.CoopOpPrefix + "open"})
	if !work.IsRefusal(err) || work.RefusalCode(err) != work.CodeCopyNotReleased || !work.KnownRefusalCode(work.RefusalCode(err)) {
		t.Fatalf("open task: %v", err)
	}
	if r := s.state(t).Resource; r.State != work.ResourceActive {
		t.Fatalf("a refused action changes nothing: %+v", r)
	}
	s.edit(t, scenWork, func(st *work.State) { st.Items[0].State = work.ItemDone })
	s.seed(t, "w2", s.repo, work.Item{ID: "j1", State: work.ItemRunning, Goal: "g"})
	if err := askRelease(t, s, "neighbour"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.uc.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if r := s.state(t).Resource; r.State != work.ResourceActive || r.Last.Reason != work.ReleaseNeighbourWork {
		t.Fatalf("the neighbour stops it: %+v", r)
	}
}

// TestThePreviewNamesWhatGoesAndTheTerminalStands: the entries git does not track with their sizes, and the four states of the terminal.
func TestThePreviewNamesWhatGoesAndTheTerminalStands(t *testing.T) {
	s := newScen(t, done("i1"))
	ctx := t.Context()
	if err := s.uc.EnsureRecorded(ctx, scenWork); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.box, ".env"), []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, total, err := s.uc.Preview(ctx, scenWork)
	if err != nil || total != 1 || len(entries) != 1 || entries[0].Name != ".env" || entries[0].Bytes != 6 {
		t.Fatalf("preview: %+v %d %v", entries, total, err)
	}
	if got, err := s.uc.TerminalState(ctx, scenWork); err != nil || got != workbridgev1.BoxTerminalNone {
		t.Fatalf("no reserve: %q %v", got, err)
	}
	if grant, err := s.uc.ShellReserve(ctx, scenWork, "r1", "sess", "tmux-1"); err != nil || !grant.Granted {
		t.Fatalf("grant: %+v %v", grant, err)
	}
	if got, _ := s.uc.TerminalState(ctx, scenWork); got != workbridgev1.BoxTerminalStarting {
		t.Fatalf("reserved: %q", got)
	}
	if _, err := s.uc.ShellSettle(ctx, scenWork, "r1", "live"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.uc.TerminalState(ctx, scenWork); got != workbridgev1.BoxTerminalOpen {
		t.Fatalf("live: %q", got)
	}
	if err := s.store.PutShellReserve(ctx, scenWork, workstate.ShellReserve{ID: "r2", Tmux: "tmux-2", Generation: 1, State: workstate.ShellUnknown}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.uc.TerminalState(ctx, scenWork); got != workbridgev1.BoxTerminalUnknown {
		t.Fatalf("unknown wins: %q", got)
	}
}
