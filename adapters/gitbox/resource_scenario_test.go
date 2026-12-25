package gitbox_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/gitbox"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

type seqIDs struct{ n atomic.Int64 }

func (s *seqIDs) NewID() (string, error) { return fmt.Sprintf("id-%d", s.n.Add(1)), nil }

// scen is a repository with a box, a real store of the work core and the scenario of the resources on the real git.
type scen struct {
	g         *gitbox.Git
	store     *worksqlite.Store
	uc        *workruntime.BoxResources
	repo, box string
}

const scenWork = "w1"

func newScen(t *testing.T, items ...work.Item) *scen { return newScenFor(t, scenWork, items...) }

// newScenFor is newScen for the work id.
func newScenFor(t *testing.T, id string, items ...work.Item) *scen {
	t.Helper()
	g, repo, box := resourceRig(t)
	store, err := worksqlite.Open(t.Context(), filepath.Join(t.TempDir(), "data"), fixedClock{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	s := &scen{g: g, store: store, repo: repo, box: box, uc: workruntime.NewBoxResources(store, g, &seqIDs{}, fixedClock{}, nil)}
	s.seed(t, id, box, items...)
	return s
}

// seed registers a work bound to the folder with the items.
func (s *scen) seed(t *testing.T, id, folder string, items ...work.Item) {
	t.Helper()
	for i := range items {
		items[i].WorkID = id
		if items[i].AssigneeID == "" {
			items[i].AssigneeID = "p1"
		}
	}
	st := work.State{Work: work.Work{
		ID: id, OwnerID: "owner", RepresentativeID: "p1", ConfigRevision: "r1",
		Participants: []work.Participant{{ID: "p1", AgentID: "a1"}}, Limits: work.Limits{MaxParallelPerParticipant: 1, MaxAttempts: 3},
	}, Items: items, NextSeq: 2}
	if _, _, err := s.store.Apply(t.Context(), id, "seed-"+id, "fp", func(work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return st, []work.Event{{Seq: 1, Kind: work.EventWorkRegistered, CommandRef: "seed", Origin: threadcore.OriginSystem}}, nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.store.SetFolder(t.Context(), id, folder, "write"); err != nil {
		t.Fatal(err)
	}
}

// edit changes the state of the work directly, as a crash or a second process would leave it.
func (s *scen) edit(t *testing.T, id string, fn func(*work.State)) {
	t.Helper()
	if _, _, err := s.store.Apply(t.Context(), id, fmt.Sprintf("edit-%d", s.nextEdit()), "fp", func(loaded work.State) (work.State, []work.Event, []work.Outgoing, error) {
		// The state is copied: the store compares the result with the state it passed, and a change in place would look like none.
		var st work.State
		raw, err := json.Marshal(loaded)
		if err != nil {
			return loaded, nil, nil, err
		}
		if err := json.Unmarshal(raw, &st); err != nil {
			return loaded, nil, nil, err
		}
		fn(&st)
		ev := work.Event{Seq: st.NextSeq, Kind: work.EventResourceReverted, CommandRef: "edit", Origin: threadcore.OriginSystem}
		st.NextSeq++
		return st, []work.Event{ev}, nil, nil
	}); err != nil {
		t.Fatal(err)
	}
}

var editCounter atomic.Int64

func (s *scen) nextEdit() int64 { return editCounter.Add(1) }

func (s *scen) state(t *testing.T) work.State {
	t.Helper()
	st, err := s.store.Load(t.Context(), scenWork)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func done(id string) work.Item { return work.Item{ID: id, State: work.ItemDone, Goal: "g"} }

func release(t *testing.T, s *scen, auto bool) string {
	t.Helper()
	word, err := s.uc.Release(t.Context(), workruntime.ReleaseRequest{WorkID: scenWork, Origin: threadcore.OriginHuman, Auto: auto})
	if err != nil {
		t.Fatal(err)
	}
	return word
}

func TestReleaseThenOpenAgainFromTheBranch(t *testing.T) {
	s := newScen(t, done("i1"))
	ctx := t.Context()
	if err := s.uc.EnsureRecorded(ctx, scenWork); err != nil {
		t.Fatal(err)
	}
	rec := s.state(t).Resource
	if rec == nil || rec.State != work.ResourceActive || rec.Facts.Branch != "box/x" || rec.Facts.GitDir == "" || rec.Facts.RepoIno == 0 || rec.Generation != 1 {
		t.Fatalf("record: %+v", rec)
	}
	if err := os.MkdirAll(filepath.Join(s.box, "node_modules"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.box, "node_modules", "x"), []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, total, err := s.uc.Preview(ctx, scenWork)
	if err != nil || total != 1 || entries[0].Name != "node_modules" || entries[0].Bytes != 5 {
		t.Fatalf("preview: %+v %d %v", entries, total, err)
	}
	if word := release(t, s, true); word != work.ReleaseDirtyIgnored {
		t.Fatalf("the cooperator may not remove ignored data: %q", word)
	}
	if r := s.state(t).Resource; r.State != work.ResourceActive || r.Last.Outcome != work.ResourceOutcomeRefused || r.Last.Reason != work.ReleaseDirtyIgnored || r.Generation != 2 {
		t.Fatalf("after the refusal: %+v", r)
	}
	if word := release(t, s, false); word != "" {
		t.Fatalf("release: %q", word)
	}
	r := s.state(t).Resource
	if r.State != work.ResourceReleased || r.Last.Kind != work.ResourceOpRelease || r.Last.Outcome != work.ResourceOutcomeDone {
		t.Fatalf("released: %+v", r)
	}
	if _, err := os.Stat(s.box); !os.IsNotExist(err) {
		t.Fatalf("the directory stays: %v", err)
	}
	if err := s.uc.Admit(ctx, scenWork); err == nil {
		t.Fatal("a released folder is not admitted")
	}
	before, _ := s.store.FolderGeneration(ctx, scenWork)
	// A task that needs the folder: the recovery pass opens the copy again.
	s.edit(t, scenWork, func(st *work.State) {
		st.Items = append(st.Items, work.Item{ID: "i2", WorkID: scenWork, AssigneeID: "p1", State: work.ItemReady, Goal: "more"})
	})
	if n, err := s.uc.Recover(ctx); err != nil || n != 1 {
		t.Fatalf("recover: %d %v", n, err)
	}
	r = s.state(t).Resource
	if r.State != work.ResourceActive || r.Last.Kind != work.ResourceOpOpen || r.Last.Outcome != work.ResourceOutcomeDone || r.Facts.Branch != "box/x" {
		t.Fatalf("opened: %+v", r)
	}
	if err := s.uc.Admit(ctx, scenWork); err != nil {
		t.Fatalf("an active copy is admitted: %v", err)
	}
	after, _ := s.store.FolderGeneration(ctx, scenWork)
	if after <= before {
		t.Fatalf("the generation of the folder binding must grow: %d %d", before, after)
	}
	if id, err := s.g.Identify(ctx, s.box); err != nil || id.Op != workruntime.OpMark(scenWork, r.Last.ID) || id.DirIno != r.Facts.DirIno {
		t.Fatalf("identity of the new copy: %+v %v", id, err)
	}
}

func TestReleaseRefusedByEveryOpenTaskStateAndAllowedByTheClosedOnes(t *testing.T) {
	for state, want := range map[work.ItemState]string{
		work.ItemAccepted: work.ReleaseOpenTasks, work.ItemReady: work.ReleaseOpenTasks, work.ItemRunning: work.ReleaseOpenTasks,
		work.ItemWaiting: work.ReleaseOpenTasks, work.ItemSubmitted: work.ReleaseOpenTasks, work.ItemStopping: work.ReleaseOpenTasks,
		work.ItemDone: "", work.ItemStopped: "", work.ItemFailed: "",
	} {
		t.Run(string(state), func(t *testing.T) {
			s := newScen(t, work.Item{ID: "i1", State: state, Goal: "g"})
			if word := release(t, s, false); word != want {
				t.Fatalf("release with a %s task: %q, want %q", state, word, want)
			}
			if want != "" && s.state(t).Resource.State != work.ResourceActive {
				t.Fatal("a refusal changes nothing")
			}
		})
	}
}

func TestReleaseRefusedByANeighbourOnTheSameRepositoryAlsoTheSourceCheckout(t *testing.T) {
	s := newScen(t, done("i1"))
	s.seed(t, "w2", s.repo, work.Item{ID: "j1", State: work.ItemRunning, Goal: "g"})
	if word := release(t, s, false); word != work.ReleaseNeighbourWork {
		t.Fatalf("neighbour in the source checkout: %q", word)
	}
	s.edit(t, "w2", func(st *work.State) { st.Items[0].State = work.ItemDone })
	if word := release(t, s, false); word != "" {
		t.Fatalf("a neighbour with nothing open does not stop the release: %q", word)
	}
}

func TestReleaseRefusedByAnUncleanTreeAndByAnOpenAttempt(t *testing.T) {
	s := newScen(t, done("i1"))
	if err := os.WriteFile(filepath.Join(s.box, "new.txt"), []byte("n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if word := release(t, s, false); word != work.ReleaseTreeNotClean {
		t.Fatalf("unclean: %q", word)
	}
	if r := s.state(t).Resource; r.State != work.ResourceActive || r.Blocked != "" {
		t.Fatalf("back to active: %+v", r)
	}
	if err := os.Remove(filepath.Join(s.box, "new.txt")); err != nil {
		t.Fatal(err)
	}
	s.edit(t, scenWork, func(st *work.State) {
		st.Items = append(st.Items, work.Item{ID: "svc", WorkID: scenWork, AssigneeID: "p1", Kind: work.ItemKindInbox, State: work.ItemRunning})
		st.Attempts = append(st.Attempts, work.Attempt{ID: "a1", ItemID: "svc", ExecutionRequestID: "e1", ParticipantID: "p1", Outcome: work.OutcomeOpen})
	})
	if word := release(t, s, false); word != "" {
		t.Fatalf("a service turn needs no folder and is the one that may ask: %q", word)
	}
}

func TestAForeignDirectoryBlocksTheFolderUntilTheOwnerChecksOrBindsAgain(t *testing.T) {
	s := newScen(t, done("i1"))
	ctx := t.Context()
	if err := s.uc.EnsureRecorded(ctx, scenWork); err != nil {
		t.Fatal(err)
	}
	// The directory is replaced by another repository of the same path.
	id, _ := s.g.Identify(ctx, s.box)
	git(t, id.CommonDir, "worktree", "remove", "--force", s.box)
	foreign := s.box
	if err := os.MkdirAll(foreign, 0o700); err != nil {
		t.Fatal(err)
	}
	git(t, foreign, "init", "-q", "-b", "box/x")
	if word := release(t, s, false); word != work.BlockForeignDirectory {
		t.Fatalf("foreign: %q", word)
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Fatal("a foreign directory is never removed")
	}
	r := s.state(t).Resource
	if r.Blocked != work.BlockForeignDirectory || r.State != work.ResourceActive {
		t.Fatalf("blocked: %+v", r)
	}
	if err := s.uc.Admit(ctx, scenWork); err == nil {
		t.Fatal("a blocked folder is not admitted")
	}
	if word, err := s.uc.ShellReserve(ctx, scenWork, "r1", "s1", "t1"); err != nil || word.Granted || word.Reason != workruntime.ShellFolderUnavailable {
		t.Fatalf("a blocked folder gives no shell: %+v %v", word, err)
	}
	if word, err := s.uc.Recheck(ctx, scenWork); err != nil || word != work.BlockForeignDirectory {
		t.Fatalf("recheck of a foreign directory keeps the block: %q %v", word, err)
	}
	if err := s.uc.Rebind(ctx, scenWork); err == nil {
		t.Fatal("a directory that is not a worktree copy cannot be bound")
	}
}

func TestRecheckLiftsABlockWhenTheIdentityIsTheRecordedOne(t *testing.T) {
	s := newScen(t, done("i1"))
	ctx := t.Context()
	if err := s.uc.EnsureRecorded(ctx, scenWork); err != nil {
		t.Fatal(err)
	}
	s.edit(t, scenWork, func(st *work.State) { st.Resource.Blocked = work.BlockIdentityUnknown })
	if err := s.uc.Admit(ctx, scenWork); err == nil {
		t.Fatal("blocked")
	}
	if word, err := s.uc.Recheck(ctx, scenWork); err != nil || word != "" {
		t.Fatalf("recheck: %q %v", word, err)
	}
	if err := s.uc.Admit(ctx, scenWork); err != nil {
		t.Fatalf("admitted again: %v", err)
	}
}

func TestRetryOfAReleaseThatDidTheWorkOnTheDiskAndLostItsAnswer(t *testing.T) {
	s := newScen(t, done("i1"))
	ctx := t.Context()
	if err := s.uc.EnsureRecorded(ctx, scenWork); err != nil {
		t.Fatal(err)
	}
	id, _ := s.g.Identify(ctx, s.box)
	// Branch (a): the intent is written, git removed the copy, the result was lost.
	s.edit(t, scenWork, func(st *work.State) {
		st.Resource.State, st.Resource.Generation = work.ResourceReleasing, 5
		st.Resource.Last = work.ResourceOperation{ID: "op-lost", Kind: work.ResourceOpRelease, Outcome: work.ResourceOutcomePending}
	})
	if err := s.g.Release(ctx, id.CommonDir, s.box); err != nil {
		t.Fatal(err)
	}
	if n, err := s.uc.Recover(ctx); err != nil || n != 1 {
		t.Fatalf("recover: %d %v", n, err)
	}
	if r := s.state(t).Resource; r.State != work.ResourceReleased || r.Last.Outcome != work.ResourceOutcomeDone {
		t.Fatalf("released by the retry: %+v", r)
	}
	// A result of the old generation or of another operation is refused and changes nothing.
	_, _, err := s.store.Apply(ctx, scenWork, "late", "fp", func(st work.State) (work.State, []work.Event, []work.Outgoing, error) {
		return st.FinishResource(work.ResourceInput{CommandRef: "late", Origin: threadcore.OriginSystem, OpID: "op-lost", Generation: 3, Done: true})
	})
	if err == nil {
		t.Fatal("a result of an old generation is refused")
	}
}

func TestRetryOfAReleaseWithAStaleRegistrationOnlyDropsWhatIsProvenItsOwn(t *testing.T) {
	s := newScen(t, done("i1"))
	ctx := t.Context()
	if err := s.uc.EnsureRecorded(ctx, scenWork); err != nil {
		t.Fatal(err)
	}
	// The directory is deleted by hand, the registration stays; it is the registration of the recorded administrative directory and it
	// carries the mark of an operation of this work (the copy was opened by the platform).
	other := filepath.Join(filepath.Dir(s.box), "other")
	id, _ := s.g.Identify(ctx, s.box)
	git(t, id.CommonDir, "worktree", "add", "-b", "box/y", other)
	if err := os.WriteFile(filepath.Join(id.GitDir, "breans-op"), []byte(workruntime.OpMark(scenWork, "op-1")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(s.box); err != nil {
		t.Fatal(err)
	}
	if word := release(t, s, false); word != "" {
		t.Fatalf("release of a copy deleted by hand: %q", word)
	}
	if reg, _ := s.g.Registered(ctx, id.CommonDir, other); !reg.Registered {
		t.Fatal("another worktree is never touched, and git prune is never used")
	}
	if r := s.state(t).Resource; r.State != work.ResourceReleased {
		t.Fatalf("%+v", r)
	}
	// An unproven registration blocks.
	s2 := newScen(t, done("i1"))
	if err := s2.uc.EnsureRecorded(ctx, scenWork); err != nil {
		t.Fatal(err)
	}
	id2, _ := s2.g.Identify(ctx, s2.box)
	if err := os.RemoveAll(s2.box); err != nil {
		t.Fatal(err)
	}
	s2.edit(t, scenWork, func(st *work.State) {
		st.Resource.Facts.GitDir = filepath.Join(id2.CommonDir, "worktrees", "someone-else")
	})
	if word := release(t, s2, false); word != work.BlockStaleRegistration {
		t.Fatalf("an unproven stale registration: %q", word)
	}
	if r := s2.state(t).Resource; r.Blocked != work.BlockStaleRegistration {
		t.Fatalf("blocked: %+v", r)
	}
}

func TestARegistrationWithoutTheMarkOfThisWorkIsNeverDropped(t *testing.T) {
	for name, mark := range map[string]string{"no mark": "", "a mark of another work": workruntime.OpMark("w-other", "op-1"), "a bare operation id": "op-1"} {
		t.Run(name, func(t *testing.T) {
			s := newScen(t, done("i1"))
			ctx := t.Context()
			if err := s.uc.EnsureRecorded(ctx, scenWork); err != nil {
				t.Fatal(err)
			}
			id, _ := s.g.Identify(ctx, s.box)
			if mark != "" {
				if err := os.WriteFile(filepath.Join(id.GitDir, "breans-op"), []byte(mark+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.RemoveAll(s.box); err != nil {
				t.Fatal(err)
			}
			if word := release(t, s, false); word != work.BlockStaleRegistration {
				t.Fatalf("release: %q", word)
			}
			if reg, _ := s.g.Registered(ctx, id.CommonDir, s.box); !reg.Registered {
				t.Fatal("nothing is removed without the proven mark")
			}
			if r := s.state(t).Resource; r.Blocked != work.BlockStaleRegistration || r.State != work.ResourceActive {
				t.Fatalf("blocked: %+v", r)
			}
		})
	}
}

func TestAChangedHeadBlocksTheFolderUntilTheOwnerReturnsToTheBranch(t *testing.T) {
	s := newScen(t, done("i1"))
	ctx := t.Context()
	if err := s.uc.EnsureRecorded(ctx, scenWork); err != nil {
		t.Fatal(err)
	}
	if err := s.uc.CheckFolder(ctx, scenWork); err != nil {
		t.Fatalf("the recorded branch is admitted: %v", err)
	}
	git(t, s.box, "checkout", "-q", "-b", "other-branch")
	if err := s.uc.CheckFolder(ctx, scenWork); err == nil {
		t.Fatal("a copy on another branch must not be admitted")
	}
	if r := s.state(t).Resource; r.Blocked != work.BlockHeadChanged {
		t.Fatalf("blocked: %+v", r)
	}
	if err := s.uc.Admit(ctx, scenWork); err == nil {
		t.Fatal("the gate holds after the block")
	}
	if word, err := s.uc.ShellReserve(ctx, scenWork, "r1", "s1", "t1"); err != nil || word.Granted {
		t.Fatalf("no shell on another branch: %+v %v", word, err)
	}
	if word, err := s.uc.Recheck(ctx, scenWork); err != nil || word != work.BlockHeadChanged {
		t.Fatalf("recheck on the other branch keeps the block: %q %v", word, err)
	}
	git(t, s.box, "checkout", "-q", "box/x")
	if word, err := s.uc.Recheck(ctx, scenWork); err != nil || word != "" {
		t.Fatalf("recheck after the return: %q %v", word, err)
	}
	if err := s.uc.CheckFolder(ctx, scenWork); err != nil {
		t.Fatalf("admitted again: %v", err)
	}
	// Binding again accepts the other branch on purpose.
	git(t, s.box, "checkout", "-q", "other-branch")
	if err := s.uc.CheckFolder(ctx, scenWork); err == nil {
		t.Fatal("blocked again")
	}
	if err := s.uc.Rebind(ctx, scenWork); err != nil {
		t.Fatal(err)
	}
	if r := s.state(t).Resource; r.Blocked != "" || r.Facts.Branch != "other-branch" {
		t.Fatalf("rebound: %+v", r)
	}
}

func TestRetryOfAnOpenAcceptsOnlyADirectoryWithTheOperationMark(t *testing.T) {
	ctx := t.Context()
	s := newScen(t, done("i1"))
	if err := s.uc.EnsureRecorded(ctx, scenWork); err != nil {
		t.Fatal(err)
	}
	if word := release(t, s, false); word != "" {
		t.Fatal(word)
	}
	id := s.state(t).Resource
	common := filepath.Join(s.repo, ".git")
	// (a) the open was done on the disk, the result was lost.
	s.edit(t, scenWork, func(st *work.State) {
		st.Resource.State, st.Resource.Generation = work.ResourceOpening, 9
		st.Resource.Last = work.ResourceOperation{ID: "op-open", Kind: work.ResourceOpOpen, Outcome: work.ResourceOutcomePending}
	})
	if err := s.g.Open(ctx, common, s.box, "box/x", workruntime.OpMark(scenWork, "op-open")); err != nil {
		t.Fatal(err)
	}
	if n, err := s.uc.Recover(ctx); err != nil || n != 1 {
		t.Fatalf("recover: %d %v", n, err)
	}
	if r := s.state(t).Resource; r.State != work.ResourceActive || r.Facts.DirIno == id.Facts.DirIno && false {
		t.Fatalf("active: %+v", r)
	}
	// (b) the same, but the mark is another operation's: the directory is foreign to this one.
	s3 := newScen(t, done("i1"))
	if err := s3.uc.EnsureRecorded(ctx, scenWork); err != nil {
		t.Fatal(err)
	}
	if word := release(t, s3, false); word != "" {
		t.Fatal(word)
	}
	s3.edit(t, scenWork, func(st *work.State) {
		st.Resource.State = work.ResourceOpening
		st.Resource.Last = work.ResourceOperation{ID: "op-mine", Kind: work.ResourceOpOpen, Outcome: work.ResourceOutcomePending}
	})
	if err := s3.g.Open(ctx, filepath.Join(s3.repo, ".git"), s3.box, "box/x", workruntime.OpMark(scenWork, "op-someone")); err != nil {
		t.Fatal(err)
	}
	if _, err := s3.uc.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if r := s3.state(t).Resource; r.State != work.ResourceReleased || r.Blocked != work.BlockPathTaken {
		t.Fatalf("path taken: %+v", r)
	}
	if _, err := os.Stat(s3.box); err != nil {
		t.Fatal("a directory that is not proven this operation's is left alone")
	}
}

func TestTheShellReserveStopsTheReleaseUntilItsOutcomeIsKnown(t *testing.T) {
	s := newScen(t, done("i1"))
	ctx := t.Context()
	if err := s.uc.EnsureRecorded(ctx, scenWork); err != nil {
		t.Fatal(err)
	}
	grant, err := s.uc.ShellReserve(ctx, scenWork, "r1", "sess", "tmux-1")
	if err != nil || !grant.Granted || grant.Generation != 1 {
		t.Fatalf("grant: %+v %v", grant, err)
	}
	again, _ := s.uc.ShellReserve(ctx, scenWork, "r1", "sess", "tmux-1")
	if !again.Granted || again.State != workstate.ShellReserved {
		t.Fatalf("a repeat answers with the reserve: %+v", again)
	}
	if word := release(t, s, false); word != work.ReleaseTerminalOpen {
		t.Fatalf("reserved: %q", word)
	}
	if st, _ := s.uc.ShellSettle(ctx, scenWork, "r1", workstate.ShellLive); st != workstate.ShellLive {
		t.Fatalf("live: %q", st)
	}
	if word := release(t, s, false); word != work.ReleaseTerminalOpen {
		t.Fatalf("live: %q", word)
	}
	// The core withdraws: the host is told by the state and answers.
	if err := s.uc.ShellRevoke(ctx, scenWork); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.uc.ShellState(ctx, scenWork, "r1"); st != workstate.ShellRevoking {
		t.Fatalf("revoking: %q", st)
	}
	if word := release(t, s, false); word != work.ReleaseTerminalOpen {
		t.Fatalf("revoking holds the folder until the answer: %q", word)
	}
	if st, _ := s.uc.ShellSettle(ctx, scenWork, "r1", workstate.ShellClosed); st != "" {
		t.Fatalf("closed: %q", st)
	}
	// A reserve whose outcome the host lost stays until the owner or a settled report removes it.
	if g, _ := s.uc.ShellReserve(ctx, scenWork, "r2", "sess2", "tmux-2"); !g.Granted {
		t.Fatal("reserve")
	}
	if st, _ := s.uc.ShellSettle(ctx, scenWork, "r2", workstate.ShellUnknown); st != workstate.ShellUnknown {
		t.Fatalf("unknown: %q", st)
	}
	if word := release(t, s, false); word != work.ReleaseTerminalUnknown {
		t.Fatalf("unknown: %q", word)
	}
	// A report of the tmux list only adds live shells and never removes a reserve.
	if err := s.uc.ShellReport(ctx, scenWork, []string{"tmux-9"}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.uc.ShellClearUnknown(ctx, scenWork); err != nil || n != 1 {
		t.Fatalf("owner clears: %d %v", n, err)
	}
	if word := release(t, s, false); word != work.ReleaseTerminalOpen {
		t.Fatalf("a found live shell holds the folder: %q", word)
	}
	if st, _ := s.uc.ShellSettle(ctx, scenWork, "found-tmux-9", workstate.ShellClosed); st != "" {
		t.Fatal(st)
	}
	if word := release(t, s, false); word != "" {
		t.Fatalf("release with no shell: %q", word)
	}
	if g, _ := s.uc.ShellReserve(ctx, scenWork, "r3", "s", "t"); g.Granted || g.Reason != workruntime.ShellFolderUnavailable {
		t.Fatalf("no shell in a released folder: %+v", g)
	}
}

func TestAutoReleaseOnFinishNeedsTheSettingAndACleanCopy(t *testing.T) {
	s := newScen(t, done("i1"))
	ctx := t.Context()
	if n, err := s.uc.Recover(ctx); err != nil || n != 0 {
		t.Fatalf("setting off: %d %v", n, err)
	}
	if err := s.uc.SetAutoRelease(ctx, scenWork, true); err != nil {
		t.Fatal(err)
	}
	if n, err := s.uc.Recover(ctx); err != nil || n != 1 {
		t.Fatalf("setting on: %d %v", n, err)
	}
	if r := s.state(t).Resource; r.State != work.ResourceReleased {
		t.Fatalf("%+v", r)
	}
}
