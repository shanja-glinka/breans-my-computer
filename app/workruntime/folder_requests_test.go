package workruntime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// folderLink is the link to Core of a test: it hands out the queued requests once and records the answers.
type folderLink struct {
	mu        sync.Mutex
	queue     []workstate.FolderRequest
	active    bool
	pollErr   error
	answerErr error
	answers   []workstate.FolderAnswer
	got       chan struct{}
}

func newFolderLink(reqs ...workstate.FolderRequest) *folderLink {
	return &folderLink{queue: reqs, got: make(chan struct{}, 16)}
}

func (l *folderLink) PollFolders(_ context.Context, limit int) (workstate.FolderPoll, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pollErr != nil {
		return workstate.FolderPoll{}, l.pollErr
	}
	n := min(limit, len(l.queue))
	out := workstate.FolderPoll{Requests: slices.Clone(l.queue[:n]), Active: l.active}
	l.queue = l.queue[n:]
	return out, nil
}

func (l *folderLink) AnswerFolder(_ context.Context, a workstate.FolderAnswer) error {
	l.mu.Lock()
	l.answers = append(l.answers, a)
	err := l.answerErr
	l.mu.Unlock()
	l.got <- struct{}{}
	return err
}

func (l *folderLink) answer(t *testing.T, i int) workstate.FolderAnswer {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if i >= len(l.answers) {
		t.Fatalf("answer %d of %d", i, len(l.answers))
	}
	return l.answers[i]
}

type fakeDialog struct {
	path    string
	err     error
	release chan struct{}
	calls   int
	mu      sync.Mutex
}

func (d *fakeDialog) Pick(ctx context.Context) (string, error) {
	d.mu.Lock()
	d.calls++
	d.mu.Unlock()
	if d.release != nil {
		select {
		case <-d.release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return d.path, d.err
}

func folderRequestsRig(t *testing.T, dialog workstate.FolderDialog, reqs ...workstate.FolderRequest) (*FolderRequests, *folderLink, *rig, *memFolders, folderRig) {
	t.Helper()
	r := newRig()
	folders := newMemFolders()
	folders.store = r.st
	fr := newFolderRig(t)
	link := newFolderLink(reqs...)
	return NewFolderRequests(link, memChooser{folders}, r.st, fr.policy, dialog), link, r, folders, fr
}

func TestFolderRequestsListCreateChooseWithATempHome(t *testing.T) {
	t.Parallel()
	uc, link, _, folders, fr := folderRequestsRig(t, nil,
		workstate.FolderRequest{ID: "r1", WorkID: "w-new", Kind: "list", Input: "~/pr"},
		workstate.FolderRequest{ID: "r2", WorkID: "w-new", Kind: "create", Parent: "", Name: "fresh"},
	)
	if err := os.MkdirAll(filepath.Join(fr.home, "proj", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fr.home, "proj", "AGENTS.md"), []byte("rules"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The create request names its parent as a listing shows it: the real path of the home directory.
	link.queue[1].Parent = fr.home
	out, err := uc.Execute(context.Background())
	if err != nil || out.Served != 2 || out.Remote != nil {
		t.Fatalf("pass: %+v, %v", out, err)
	}
	list := link.answer(t, 0)
	if list.Outcome != workstate.FolderOK || list.Listing == nil || list.Listing.Dir != fr.home || list.Listing.Prefix != "pr" ||
		len(list.Listing.Entries) != 1 || list.Listing.Entries[0].Name != "proj" || !list.Listing.Entries[0].Repo || !slices.Equal(list.Listing.Entries[0].Docs, []string{"AGENTS.md"}) {
		t.Fatalf("list answer: %+v %+v", list, list.Listing)
	}
	created := link.answer(t, 1)
	fresh := filepath.Join(fr.home, "fresh")
	if created.Outcome != workstate.FolderOK || created.Listing == nil || created.Listing.Dir != fresh || created.Listing.Current.Name != "fresh" || len(created.Listing.Entries) != 0 {
		t.Fatalf("create answer: %+v %+v", created, created.Listing)
	}
	if info, err := os.Stat(fresh); err != nil || !info.IsDir() {
		t.Fatalf("the directory was not made: %v", err)
	}

	link.queue = []workstate.FolderRequest{{ID: "r3", WorkID: "w-new", Kind: "choose", Path: fresh}, {ID: "r4", WorkID: "w-new", Kind: "choose", Path: filepath.Join(fr.home, "proj"), Mode: "read"}}
	if _, err := uc.Execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	chosen := link.answer(t, 2)
	if chosen.Outcome != workstate.FolderOK || chosen.Folder == nil || chosen.Folder.Name != "fresh" || chosen.Folder.Mode != "write" || chosen.Folder.Repo {
		t.Fatalf("choose with the default mode: %+v %+v", chosen, chosen.Folder)
	}
	if folders.paths["w-new"] != filepath.Join(fr.home, "proj") || folders.modes["w-new"] != "read" {
		t.Fatalf("stored %q %q", folders.paths["w-new"], folders.modes["w-new"])
	}
	again := link.answer(t, 3)
	if again.Folder == nil || again.Folder.Name != "proj" || again.Folder.Mode != "read" || !again.Folder.Repo || !slices.Equal(again.Folder.Docs, []string{"AGENTS.md"}) {
		t.Fatalf("choose a project: %+v %+v", again, again.Folder)
	}
	if strings.Contains(fmt.Sprintf("%+v", again.Folder), fr.home) {
		t.Fatalf("the chosen folder carries a path: %+v", again.Folder)
	}
}

func TestFolderStackIsReadOnlyForTheCurrentAndChosenDirectories(t *testing.T) {
	t.Parallel()
	uc, link, _, _, fr := folderRequestsRig(t, nil)
	project := filepath.Join(fr.home, "project")
	child := filepath.Join(project, "web")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	var reads []string
	uc.WithStack(func(dir string) *workbridgev1.FolderStack {
		reads = append(reads, dir)
		return &workbridgev1.FolderStack{Names: []string{"python", "node"}, Runs: []string{"npm"}}
	})
	link.queue = []workstate.FolderRequest{
		{ID: "r1", WorkID: "w-new", Kind: "list", Input: project, WantStack: true},
		{ID: "r2", WorkID: "w-new", Kind: "list", Input: project},
		{ID: "r3", WorkID: "w-new", Kind: "choose", Path: project, WantStack: true},
	}
	if _, err := uc.Execute(t.Context()); err != nil {
		t.Fatal(err)
	}
	list := link.answer(t, 0).Listing
	if list == nil || list.Current.Stack == nil || len(list.Entries) != 1 || list.Entries[0].Stack != nil {
		t.Fatalf("listing: %+v", list)
	}
	if list := link.answer(t, 1).Listing; list == nil || list.Current.Stack != nil {
		t.Fatalf("listing without a request for stack: %+v", list)
	}
	if choice := link.answer(t, 2).Folder; choice == nil || choice.Stack == nil || choice.Name != "project" {
		t.Fatalf("choice: %+v", choice)
	}
	if !slices.Equal(reads, []string{project, project}) {
		t.Fatalf("directories inspected: %v", reads)
	}
}

func TestFolderRequestsRefuseWithWordsNeverPaths(t *testing.T) {
	t.Parallel()
	uc, link, r, _, fr := folderRequestsRig(t, nil)
	proj := filepath.Join(fr.home, "proj")
	link.queue = []workstate.FolderRequest{
		{ID: "a", WorkID: "w-new", Kind: "choose", Path: fr.home},                        // the home directory
		{ID: "b", WorkID: "w-new", Kind: "choose", Path: filepath.Join(fr.home, ".ssh")}, // protected
		{ID: "c", WorkID: "w-new", Kind: "create", Parent: fr.home, Name: "proj"},        // exists
		{ID: "d", WorkID: "w-new", Kind: "create", Parent: fr.home, Name: "../x"},        // bad name
		{ID: "e", WorkID: "w-new", Kind: "list", Input: "/etc"},                          // outside home
		{ID: "f", WorkID: "w-new", Kind: "choose", Path: filepath.Join(fr.home, "nope")}, // missing
		{ID: "g", WorkID: "w-new", Kind: "rm"},                                           // unknown kind
		{ID: "h", WorkID: "w-new", Kind: "choose", Path: proj, Mode: "rw"},               // unknown mode
	}
	if _, err := uc.Execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Eight requests exceed one poll of the link's own limit only if the link says so; the rig hands out all of them.
	want := []string{FolderHome, FolderProtected, FolderExists, FolderBadName, FolderOutside, FolderNotFound, workbridgev1.FolderReasonInvalid, FolderMode}
	for i, reason := range want {
		a := link.answer(t, i)
		if a.Outcome != workstate.FolderRefused || a.Reason != reason || a.Listing != nil || a.Folder != nil {
			t.Errorf("answer %d: %+v, want refused %s", i, a, reason)
		}
		if strings.Contains(a.Reason, fr.home) || strings.ContainsAny(a.Reason, "/\\") {
			t.Errorf("answer %d reason %q carries a path", i, a.Reason)
		}
	}
	// A registered work: the choice is refused with work_registered and nothing is stored.
	r.register(t)
	link.queue = []workstate.FolderRequest{{ID: "z", WorkID: testWorkID, Kind: "choose", Path: proj}}
	if _, err := uc.Execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	if a := link.answer(t, len(want)); a.Outcome != workstate.FolderRefused || a.Reason != workbridgev1.FolderReasonWorkRegistered {
		t.Fatalf("registered work: %+v", a)
	}
}

func TestFolderRequestsReportCoreFailuresInTheOutcome(t *testing.T) {
	t.Parallel()
	uc, link, _, _, _ := folderRequestsRig(t, nil)
	link.pollErr = errors.New("core down")
	out, err := uc.Execute(context.Background())
	if err != nil || out.Remote == nil || out.Served != 0 {
		t.Fatalf("poll failure: %+v, %v", out, err)
	}
	link.pollErr = nil
	link.active = true
	link.queue = []workstate.FolderRequest{{ID: "a", WorkID: "w", Kind: "list"}}
	link.answerErr = errors.New("answer lost")
	out, err = uc.Execute(context.Background())
	if err != nil || out.Remote == nil || out.Served != 1 || !out.Active {
		t.Fatalf("answer failure: %+v, %v", out, err)
	}
}

func TestFolderRequestsDialog(t *testing.T) {
	t.Parallel()
	t.Run("picked folder goes through the choose path", func(t *testing.T) {
		t.Parallel()
		dialog := &fakeDialog{}
		uc, link, _, folders, fr := folderRequestsRig(t, dialog, workstate.FolderRequest{ID: "d1", WorkID: "w-new", Kind: "dialog", Mode: "read", WantStack: true})
		dialog.path = filepath.Join(fr.home, "proj")
		uc.WithStack(func(dir string) *workbridgev1.FolderStack {
			if dir != dialog.path {
				return nil
			}
			return &workbridgev1.FolderStack{Names: []string{"django"}, Missing: []string{"uv"}}
		})
		if _, err := uc.Execute(context.Background()); err != nil {
			t.Fatal(err)
		}
		uc.Wait()
		a := link.answer(t, 0)
		if a.Outcome != workstate.FolderOK || a.Folder == nil || a.Folder.Name != "proj" || a.Folder.Mode != "read" || folders.paths["w-new"] != dialog.path {
			t.Fatalf("dialog answer: %+v %+v, stored %q", a, a.Folder, folders.paths["w-new"])
		}
		if a.Folder.Stack == nil || !slices.Equal(a.Folder.Stack.Missing, []string{"uv"}) {
			t.Fatalf("the dialog dropped the stack: %+v", a.Folder.Stack)
		}
	})
	t.Run("cancel, unavailable and a protected pick", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name   string
			dialog func(home string) workstate.FolderDialog
			want   string
		}{
			{"cancel", func(string) workstate.FolderDialog { return &fakeDialog{err: workstate.ErrDialogCancelled} }, workbridgev1.FolderReasonDialogCancelled},
			{"unavailable", func(string) workstate.FolderDialog { return &fakeDialog{err: workstate.ErrDialogUnavailable} }, workbridgev1.FolderReasonDialogUnavailable},
			{"other failure", func(string) workstate.FolderDialog { return &fakeDialog{err: errors.New("boom")} }, workbridgev1.FolderReasonDialogUnavailable},
			{"no dialog", func(string) workstate.FolderDialog { return nil }, workbridgev1.FolderReasonDialogUnavailable},
			{"protected pick", func(home string) workstate.FolderDialog { return &fakeDialog{path: filepath.Join(home, ".ssh")} }, FolderProtected},
		}
		for _, c := range cases {
			// The rig is built first, because the pick lies in its own home directory.
			_, _, _, _, fr := folderRequestsRig(t, nil)
			r := newRig()
			folders := newMemFolders()
			folders.store = r.st
			link := newFolderLink(workstate.FolderRequest{ID: "d", WorkID: "w-new", Kind: "dialog"})
			dialog := c.dialog(fr.home)
			uc := NewFolderRequests(link, memChooser{folders}, r.st, fr.policy, dialog)
			if _, err := uc.Execute(context.Background()); err != nil {
				t.Fatal(err)
			}
			uc.Wait()
			if a := link.answer(t, 0); a.Outcome != workstate.FolderRefused || a.Reason != c.want {
				t.Errorf("%s: %+v, want %s", c.name, a, c.want)
			}
		}
	})
	t.Run("only one dialog at a time and the loop is not blocked", func(t *testing.T) {
		t.Parallel()
		dialog := &fakeDialog{release: make(chan struct{}), err: workstate.ErrDialogCancelled}
		uc, link, _, _, _ := folderRequestsRig(t, dialog,
			workstate.FolderRequest{ID: "d1", WorkID: "w-new", Kind: "dialog"},
			workstate.FolderRequest{ID: "d2", WorkID: "w-new", Kind: "dialog"},
			workstate.FolderRequest{ID: "l1", WorkID: "w-new", Kind: "list"},
		)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = uc.Execute(context.Background())
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("a dialog blocked the pass")
		}
		// The list and the second dialog are answered while the first dialog is still open.
		for range 2 {
			<-link.got
		}
		reasons := map[string]string{}
		for i := range 2 {
			a := link.answer(t, i)
			reasons[a.ID] = a.Outcome + ":" + a.Reason
		}
		if reasons["d2"] != "refused:dialog_busy" || !strings.HasPrefix(reasons["l1"], "ok") {
			t.Fatalf("answers while the dialog is open: %v", reasons)
		}
		close(dialog.release)
		uc.Wait()
		if a := link.answer(t, 2); a.ID != "d1" || a.Reason != workbridgev1.FolderReasonDialogCancelled {
			t.Fatalf("first dialog: %+v", a)
		}
	})
}

// TestFolderLimitsMatchTheWire keeps the limits of the wire equal to those of the scenarios behind it.
func TestFolderLimitsMatchTheWire(t *testing.T) {
	t.Parallel()
	if workbridgev1.MaxFolderEntries != MaxBrowseEntries || workbridgev1.MaxFolderNameBytes != maxFolderNameBytes || workbridgev1.MaxFolderPathBytes != maxFolderPathBytes {
		t.Fatalf("wire bounds %d/%d/%d, scenario bounds %d/%d/%d", workbridgev1.MaxFolderEntries, workbridgev1.MaxFolderNameBytes, workbridgev1.MaxFolderPathBytes, MaxBrowseEntries, maxFolderNameBytes, maxFolderPathBytes)
	}
	if len(repoDocNames()) > workbridgev1.MaxFolderDocs {
		t.Fatal("more instruction file names than the wire carries")
	}
}

// failingAnswers is a link whose AnswerFolder refuses the first n calls and then takes the answer.
type failingAnswers struct {
	*folderLink
	callMu   sync.Mutex
	failures int
	calls    int
}

func (f *failingAnswers) AnswerFolder(ctx context.Context, a workstate.FolderAnswer) error {
	f.callMu.Lock()
	f.calls++
	fail := f.calls <= f.failures
	f.callMu.Unlock()
	if fail {
		return errors.New("link down")
	}
	return f.folderLink.AnswerFolder(ctx, a)
}

// TestADialogAnswerIsDeliveredAgainUntilCoreTakesIt: the person picks a folder (it is set on the computer at once) while the link
// to Core is down; the answer is tried again with a growing wait until Core takes it, and is then delivered once.
func TestADialogAnswerIsDeliveredAgainUntilCoreTakesIt(t *testing.T) {
	t.Parallel()
	dialog := &fakeDialog{}
	_, _, r, folders, fr := folderRequestsRig(t, dialog)
	dialog.path = filepath.Join(fr.home, "proj")
	link := &failingAnswers{folderLink: newFolderLink(workstate.FolderRequest{ID: "d1", WorkID: "w-new", Kind: "dialog", Mode: "write"}), failures: 3}
	uc := NewFolderRequests(link, memChooser{folders}, r.st, fr.policy, dialog).WithAnswerRetry(time.Millisecond, 4*time.Millisecond)
	if _, err := uc.Execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	uc.Wait()
	link.callMu.Lock()
	calls := link.calls
	link.callMu.Unlock()
	if calls != 4 {
		t.Fatalf("answer calls = %d, want 3 failures and 1 success", calls)
	}
	if a := link.answer(t, 0); a.ID != "d1" || a.Outcome != workstate.FolderOK || a.Folder == nil || a.Folder.Name != "proj" || folders.paths["w-new"] != dialog.path {
		t.Fatalf("answer %+v %+v, stored %q", a, a.Folder, folders.paths["w-new"])
	}
	link.mu.Lock()
	n := len(link.answers)
	link.mu.Unlock()
	if n != 1 {
		t.Fatalf("Core took %d answers, want 1", n)
	}
}

// TestADialogAnswerRetryStopsWithTheProcess: when the process stops while Core still does not take the answer, the delivery ends
// instead of waiting for ever.
func TestADialogAnswerRetryStopsWithTheProcess(t *testing.T) {
	t.Parallel()
	dialog := &fakeDialog{err: workstate.ErrDialogCancelled}
	_, _, r, folders, fr := folderRequestsRig(t, dialog)
	link := &failingAnswers{folderLink: newFolderLink(workstate.FolderRequest{ID: "d1", WorkID: "w-new", Kind: "dialog"}), failures: 1 << 30}
	uc := NewFolderRequests(link, memChooser{folders}, r.st, fr.policy, dialog).WithAnswerRetry(time.Millisecond, 2*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := uc.Execute(ctx); err != nil {
		t.Fatal(err)
	}
	for {
		link.callMu.Lock()
		n := link.calls
		link.callMu.Unlock()
		if n >= 3 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	uc.Wait()
}
