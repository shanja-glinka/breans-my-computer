package worksqlite_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// errOverlap is the refusal of the check in the claim test.
var errOverlap = errors.New("the folder overlaps another work")

// reconfigurable returns a work with roles on its first revision.
func reconfigurable() work.Work {
	return work.Work{
		ID: workID, OwnerID: "owner", RepresentativeID: "p1", ConfigRevision: "asm-1",
		Participants: []work.Participant{{ID: "p1", AgentID: "agent-1", Roles: []string{"worker"}, DefaultRole: "worker"}},
		Limits:       work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 3, MaxReviewRounds: 2},
		Roles:        []work.RoleSpec{{Key: "worker"}},
	}
}

// TestReconfigureIsStoredJournaledAndProjected drives the re-registration through the store: the new revision and the
// new participant are stored, the event "work_reconfigured" carries the work entity with the new revision, and a
// reload shows the same state.
func TestReconfigureIsStoredJournaledAndProjected(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	defer closeStore(t, store)

	register := func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.RegisterWork(work.RegisterWorkInput{CommandRef: "cmd-1", Origin: threadcore.OriginHuman, Work: reconfigurable()})
	}
	if _, _, err := store.Apply(ctx, workID, "cmd-1", "fp-1", register); err != nil {
		t.Fatalf("register: %v", err)
	}
	next := reconfigurable()
	next.ConfigRevision = "asm-2"
	next.Participants = append(next.Participants, work.Participant{ID: "p2", AgentID: "agent-2", Roles: []string{"worker"}, DefaultRole: "worker"})
	reconfigure := func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return s.Reconfigure(work.ReconfigureInput{CommandRef: "cmd-2", Origin: threadcore.OriginHuman, Work: next})
	}
	rec, st, err := store.Apply(ctx, workID, "cmd-2", "fp-2", reconfigure)
	if err != nil || !rec.Applied || rec.FirstSeq != 2 || rec.LastSeq != 2 {
		t.Fatalf("reconfigure: %+v, %v", rec, err)
	}
	loaded, err := store.Load(ctx, workID)
	if err != nil || !reflect.DeepEqual(loaded.Work, st.Work) || loaded.Work.ConfigRevision != "asm-2" || len(loaded.Work.Participants) != 2 {
		t.Fatalf("loaded work = %+v, %v", loaded.Work, err)
	}
	events, err := store.JournalEvents(ctx, workID, 2, 10)
	if err != nil || len(events) != 1 || events[0].Kind != string(work.EventWorkReconfigured) || events[0].Digest == "" {
		t.Fatalf("journal = %+v, %v", events, err)
	}
	if body := string(events[0].Payload); !strings.Contains(body, `"configRevision":"asm-2"`) || !strings.Contains(body, `"id":"p2"`) {
		t.Fatalf("the payload of the event lacks the new revision: %s", body)
	}
}

// TestFolderTokenIsKeyedStableAndPathFree checks the token that names a folder in a fingerprint: it is the same for one
// path and one data directory, differs between paths and between data directories, and does not contain the path.
func TestFolderTokenIsKeyedStableAndPathFree(t *testing.T) {
	ctx := context.Background()
	dir := dataDir(t)
	store := openStore(t, dir)
	a, err := store.FolderToken(ctx, "/work/a")
	if err != nil || len(a) != 64 || strings.Contains(a, "work") {
		t.Fatalf("token = %q, %v", a, err)
	}
	if b, _ := store.FolderToken(ctx, "/work/b"); b == a {
		t.Fatal("two paths share a token")
	}
	closeStore(t, store)
	reopened := openStore(t, dir)
	defer closeStore(t, reopened)
	if again, _ := reopened.FolderToken(ctx, "/work/a"); again != a {
		t.Fatal("the token changed after a reopen")
	}
	other := openStore(t, dataDir(t))
	defer closeStore(t, other)
	if foreign, _ := other.FolderToken(ctx, "/work/a"); foreign == a {
		t.Fatal("two data directories share a salt")
	}
	if _, err := reopened.FolderToken(ctx, ""); err == nil {
		t.Fatal("an empty path got a token")
	}
}

// registerWith returns the transition that registers the work w.
func registerWith(w work.Work, ref string, outs ...work.Outgoing) workstate.Transition {
	return func(s work.State) (work.State, []work.Event, []work.Outgoing, error) {
		next, evs, _, err := s.RegisterWork(work.RegisterWorkInput{CommandRef: ref, Origin: threadcore.OriginHuman, Work: w})
		return next, evs, outs, err
	}
}

// TestApplyWithFolderIsAtomicAcrossWorks runs the registrations of many works for one folder at the same time. The
// store accepts exactly one, and the others see its folder in the transaction that would store theirs.
func TestApplyWithFolderIsAtomicAcrossWorks(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	ids := []string{"w1", "w2", "w3", "w4", "w5", "w6"}
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		accepted []string
	)
	for _, id := range ids {
		wg.Go(func() {
			w := reconfigurable()
			w.ID = id
			_, _, err := store.ApplyWithFolder(ctx, id, "reg-"+id, "fp-"+id, registerWith(w, "reg-"+id), "write", func(others []string) (string, error) {
				if slices.Contains(others, "/work/shared") {
					return "", errOverlap
				}
				return "/work/shared", nil
			}, nil, nil)
			if err == nil {
				mu.Lock()
				accepted = append(accepted, id)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(accepted) != 1 {
		t.Fatalf("%d works registered with one folder: %v", len(accepted), accepted)
	}
	if path, mode, ok, _ := store.Folder(ctx, accepted[0]); !ok || path != "/work/shared" || mode != "write" {
		t.Fatalf("folder of the winner = %q %q %v", path, mode, ok)
	}
	for _, id := range ids {
		if _, err := store.Load(ctx, id); (err == nil) != (id == accepted[0]) {
			t.Fatalf("work %s load: %v", id, err)
		}
	}
}

// TestApplyWithFolderCommitsTheFolderWithTheReceiptOrNeither checks item 21 at the store: a folder check that fails leaves
// no state, no receipt and no folder, so the same command runs again; an applied command is replayed without touching a
// folder, also when the replay names another check; and the guard sees the queued registration request.
func TestApplyWithFolderCommitsTheFolderWithTheReceiptOrNeither(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	w := reconfigurable()
	refuse := func([]string) (string, error) { return "", errOverlap }
	if _, _, err := store.ApplyWithFolder(ctx, workID, "cmd-1", "fp-1", registerWith(w, "cmd-1"), "write", refuse, nil, nil); !errors.Is(err, errOverlap) {
		t.Fatalf("refused check: %v", err)
	}
	if _, err := store.Load(ctx, workID); !errors.Is(err, workstate.ErrUnknownWork) {
		t.Fatalf("the work is registered after a refused folder: %v", err)
	}
	if _, _, ok, _ := store.Folder(ctx, workID); ok {
		t.Fatal("a folder was stored by a refused command")
	}

	queued := work.Outgoing{Kind: "register", WorkID: workID}
	accept := func([]string) (string, error) { return "/work/a", nil }
	rec, _, err := store.ApplyWithFolder(ctx, workID, "cmd-1", "fp-1", registerWith(w, "cmd-1", queued), "write", accept, nil, nil)
	if err != nil || !rec.Applied {
		t.Fatalf("apply: %+v, %v", rec, err)
	}
	var calls int
	again := func([]string) (string, error) { calls++; return "/work/b", nil }
	rec, _, err = store.ApplyWithFolder(ctx, workID, "cmd-1", "fp-1", registerWith(w, "cmd-1"), "write", again, nil, func(context.Context, workstate.PolicyRevisionHistoryReader, bool) error { calls++; return nil })
	if err != nil || !rec.Replayed || calls != 0 {
		t.Fatalf("replay: %+v, %v, steps run %d", rec, err, calls)
	}
	if path, _, _, _ := store.Folder(ctx, workID); path != "/work/a" {
		t.Fatalf("the replay moved the folder to %q", path)
	}

	var sawQueued bool
	_, _, err = store.ApplyWithFolder(ctx, workID, "cmd-2", "fp-2", func(s work.State) (work.State, []work.Event, []work.Outgoing, error) { return s, nil, nil, nil },
		"", nil, nil, func(_ context.Context, _ workstate.PolicyRevisionHistoryReader, q bool) error {
			sawQueued = q
			return errOverlap
		})
	if !errors.Is(err, errOverlap) || !sawQueued {
		t.Fatalf("guard: queued=%v err=%v, want it told about the queued registration and able to refuse", sawQueued, err)
	}
	if path, _, _, _ := store.Folder(ctx, workID); path != "/work/a" {
		t.Fatalf("an empty mode changed the folder to %q", path)
	}
	if _, _, err := store.ApplyWithFolder(ctx, workID, "cmd-3", "fp-3", registerWith(w, "cmd-3"), "bogus", nil, nil, nil); err == nil {
		t.Fatal("an unknown mode was accepted")
	}
}

// TestApplyWithFolderChecksTheStoredChoiceInItsTransaction checks that the registration transaction cannot replace a
// selected read folder with a wider mode when the owner chose read after creation preparation began.
func TestApplyWithFolderChecksTheStoredChoiceInItsTransaction(t *testing.T) {
	ctx := context.Background()
	store := openStore(t, dataDir(t))
	defer closeStore(t, store)
	if err := store.SetFolder(ctx, workID, "/work/chosen", "read"); err != nil {
		t.Fatal(err)
	}
	w := reconfigurable()
	var gotPath, gotMode string
	var gotFound bool
	checkChoice := func(path, mode string, found bool) error {
		gotPath, gotMode, gotFound = path, mode, found
		if !found || path != "/work/chosen" || mode != "write" {
			return errOverlap
		}
		return nil
	}
	checkFolder := func([]string) (string, error) { return "/work/chosen", nil }
	if _, _, err := store.ApplyWithFolder(ctx, workID, "cmd-choice", "fp-choice", registerWith(w, "cmd-choice"), "write", checkFolder, checkChoice, nil); !errors.Is(err, errOverlap) {
		t.Fatalf("registration error = %v, want refusal of the changed selected mode", err)
	}
	if gotPath != "/work/chosen" || gotMode != "read" || !gotFound {
		t.Fatalf("transaction observed chosen folder = %q %q %v", gotPath, gotMode, gotFound)
	}
	if _, err := store.Load(ctx, workID); !errors.Is(err, workstate.ErrUnknownWork) {
		t.Fatalf("work registered despite the changed selection: %v", err)
	}
	if path, mode, found, err := store.Folder(ctx, workID); err != nil || !found || path != "/work/chosen" || mode != "read" {
		t.Fatalf("selected folder after refusal = %q %q %v %v", path, mode, found, err)
	}
}
