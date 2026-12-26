package projectjobs

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
)

// slowWorker is a job that waits for a file, or for the end of its core.
type slowWorker struct{ dir string }

func (w slowWorker) Do(ctx context.Context, r Request, _ Files) Outcome {
	_ = os.WriteFile(filepath.Join(w.dir, "started-"+strconv.Itoa(r.ID)), nil, 0o600)
	for ctx.Err() == nil {
		if _, err := os.Stat(filepath.Join(w.dir, "go")); err == nil {
			return Outcome{ExitCode: 7}
		}
		time.Sleep(10 * time.Millisecond)
	}
	return Outcome{}
}

// TestJobProcess is the process of a job in the tests below; it does nothing in an ordinary run.
func TestJobProcess(t *testing.T) {
	root, id := os.Getenv("PROJECTJOBS_ROOT"), os.Getenv("PROJECTJOBS_ID")
	if root == "" {
		return
	}
	n, _ := strconv.Atoi(id)
	store, err := OpenStore(root, nil)
	if err == nil {
		err = RunJob(context.Background(), store, slowWorker{filepath.Dir(root)}, n, os.NewFile(3, "core"))
	}
	if err != nil {
		t.Fatal(err)
	}
}

type rig struct {
	t       *testing.T
	dir     string
	service *Service
	stop    context.CancelFunc
	sweep   func(string) bool
	stopped chan struct{}
}

func newRig(t *testing.T, check func(context.Context, string) (Standing, error)) *rig {
	t.Helper()
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "jobs"), nil)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, dir: dir, service: &Service{Store: store, Check: check}}
	r.start()
	t.Cleanup(func() { r.stop(); <-r.stopped })
	return r
}

func (r *rig) start() {
	ctx, cancel := context.WithCancel(context.Background())
	r.stop, r.stopped = cancel, make(chan struct{})
	s := &Supervisor{
		Store: r.service.Store, Logger: slog.New(slog.DiscardHandler), Sweep: r.sweep,
		Command: func(id int) *exec.Cmd {
			cmd := exec.Command(os.Args[0], "-test.run=^TestJobProcess$")
			cmd.Env = append(os.Environ(), "PROJECTJOBS_ROOT="+r.service.Store.root, "PROJECTJOBS_ID="+strconv.Itoa(id))
			return cmd
		},
		AwaitExit: func(int) error { return errors.New("not watched") },
	}
	go func() { s.Run(ctx); close(r.stopped) }()
}

func (r *rig) submit(req Request) Job {
	r.t.Helper()
	job, err := r.service.Submit(context.Background(), req)
	if err != nil {
		r.t.Fatal(err)
	}
	return job
}

func (r *rig) until(id int, want Status) Job {
	r.t.Helper()
	for until := time.Now().Add(20 * time.Second); time.Now().Before(until); time.Sleep(20 * time.Millisecond) {
		if job, err := r.service.Store.Get(id); err == nil && job.State.Status == want {
			return job
		}
	}
	job, _ := r.service.Store.Get(id)
	r.t.Fatalf("job %d is %+v, want %s", id, job.State, want)
	return Job{}
}

// One copy has one job at a time and one installation however often it is asked for; another copy does not wait for it; a copy that
// is taken away has none running.
func TestOneCopyRunsOneJob(t *testing.T) {
	r := newRig(t, nil)
	first := r.submit(Request{Kind: KindPrepare, Work: "w1", Folder: "/a"})
	if again := r.submit(Request{Kind: KindPrepare, Work: "w1", Folder: "/a"}); again.Request.ID != first.Request.ID {
		t.Fatalf("a second installation of one copy: %+v", again)
	}
	second := r.submit(Request{Kind: KindRun, Work: "w1", Folder: "/a"})
	other := r.submit(Request{Kind: KindRun, Work: "w2", Folder: "/b"})
	r.until(first.Request.ID, StatusRunning)
	r.until(other.Request.ID, StatusRunning)
	r.until(second.Request.ID, StatusAccepted)
	if _, err := r.service.Get("/b", second.Request.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a job of another copy is shown: %v", err)
	}
	if err := r.service.Release(context.Background(), "w1"); err != nil {
		t.Fatal(err)
	}
	r.until(first.Request.ID, StatusCancelled)
	r.until(second.Request.ID, StatusCancelled)
	if err := os.WriteFile(filepath.Join(r.dir, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if done := r.until(other.Request.ID, StatusDone); done.State.ExitCode != 7 {
		t.Fatalf("%+v", done.State)
	}
}

// A core that stops takes its jobs with it, and a job a dead core left is not running for ever.
func TestAJobEndsWithItsCore(t *testing.T) {
	r := newRig(t, nil)
	job := r.submit(Request{Kind: KindRun, Work: "w1", Folder: "/a"})
	r.until(job.Request.ID, StatusRunning)
	for until := time.Now().Add(10 * time.Second); time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(r.dir, "started-1")); err == nil {
			break
		}
	}
	r.stop()
	<-r.stopped
	if got := r.until(job.Request.ID, StatusFailed); got.State.Reason != ReasonInterrupted {
		t.Fatalf("%+v", got.State)
	}
	if _, err := r.service.Store.Update(job.Request.ID, func(st *State) bool { *st = State{Status: StatusRunning}; return true }); err != nil {
		t.Fatal(err)
	}
	r.start()
	r.until(job.Request.ID, StatusFailed)
}

// A turn waits while the dependencies are installed and never longer than there is hope: not without a core that serves the job, and
// not after installations that break again and again.
func TestATurnWaitsOnlyForALivingInstallation(t *testing.T) {
	now := time.Now()
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs"), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	standing := Standing{Need: true}
	service := &Service{Store: store, Check: func(context.Context, string) (Standing, error) { return standing, nil }}
	ask := func() Readiness {
		t.Helper()
		got, err := service.Prepare(context.Background(), "w1", "/a")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := ask(); !got.Waiting {
		t.Fatalf("%+v", got)
	}
	now = now.Add(AcceptLimit + time.Second)
	if got := ask(); got.Waiting || got.Cause != projectdeps.CauseTimeout {
		t.Fatalf("nothing serves the job, the turn waits: %+v", got)
	}
	for id := 1; id <= 3; id++ {
		if _, err := store.Update(id, func(st *State) bool { st.Status, st.EndedAt = StatusFailed, now; return true }); err != nil {
			t.Fatal(err)
		}
		if got := ask(); got.Waiting != (id < 3) {
			t.Fatalf("after %d broken installations: %+v", id, got)
		}
	}
	standing = Standing{Cause: projectdeps.CauseNoNPM}
	if got := ask(); got.Waiting || got.Cause != projectdeps.CauseNoNPM {
		t.Fatalf("%+v", got)
	}
}

// A job its caller was told is not accepted never runs: not in a core that starts later, nor in one that has just read it as queued.
func TestAJobThatWasNotAcceptedNeverRuns(t *testing.T) {
	now := time.Now()
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs"), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{Store: store}
	read, err := service.Submit(context.Background(), Request{Kind: KindRun, Work: "w1", Folder: "/a"})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(AcceptLimit + time.Second)
	told, err := service.Await(context.Background(), read.Request.ID, time.Minute)
	if err != nil || told.State.Status != StatusCancelled || told.State.Reason != ReasonNotAccepted {
		t.Fatalf("%+v %v", told.State, err)
	}
	s := &Supervisor{Store: store, children: map[int]*child{}, Command: func(int) *exec.Cmd {
		t.Error("the job was started")
		return exec.Command("/usr/bin/true")
	}}
	for _, job := range []Job{told, read} {
		if err := s.advance(job, map[string]bool{}, map[bool]int{}); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := store.Get(read.Request.ID); err != nil || got.State.Status != StatusCancelled {
		t.Fatalf("%+v %v", got.State, err)
	}
}

// Who comes to write into a copy alone gets it only when no process of a job is left there, not even one that left its group; the jobs
// of another copy go on, and the copy takes no new job before that.
func TestStopInProvesTheEnd(t *testing.T) {
	r := newRig(t, nil)
	r.stop()
	<-r.stopped
	var living atomic.Bool
	living.Store(true)
	r.sweep = func(mark string) bool { return mark == "" || !living.Load() }
	r.start()
	// The process of an earlier core has died and left something running.
	left := r.submit(Request{Kind: KindRun, Work: "w1", Folder: "/a"})
	r.until(left.Request.ID, StatusRunning)
	if _, err := r.service.Store.Update(left.Request.ID, func(st *State) bool {
		st.Status, st.Left, st.EndedAt = StatusDone, true, time.Now()
		return true
	}); err != nil {
		t.Fatal(err)
	}
	next := r.submit(Request{Kind: KindRun, Work: "w1", Folder: "/a", Write: true})
	other := r.submit(Request{Kind: KindRun, Work: "w2", Folder: "/b"})
	r.until(other.Request.ID, StatusRunning)
	if in, err := r.service.RunsIn("/a"); err != nil || len(in) != 2 {
		t.Fatalf("%+v %v", in, err)
	}
	ended := make(chan error, 1)
	go func() { ended <- r.service.StopIn(context.Background(), "/a") }()
	r.until(next.Request.ID, StatusCancelled)
	select {
	case err := <-ended:
		t.Fatalf("the copy is given away while a process lives in it: %v", err)
	case <-time.After(time.Second):
	}
	living.Store(false)
	if err := os.WriteFile(filepath.Join(r.dir, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	if in, err := r.service.RunsIn("/a"); err != nil || len(in) != 0 {
		t.Fatalf("%+v %v", in, err)
	}
	r.until(other.Request.ID, StatusDone)
}

// A picture is taken from the looks of the attempt that is asked about; a job written before attempts were kept answers for none.
func TestLatestShotIsOfTheAttempt(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs"), nil)
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{Store: store}
	paths := map[string]string{}
	for _, execution := range []string{"e1", "e2", ""} {
		job, err := service.Submit(context.Background(), Request{Kind: KindLook, Work: "w1", ExecutionID: execution, Page: &Page{}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Update(job.Request.ID, func(st *State) bool { st.Status, st.Page = StatusDone, &PageSeen{}; return true }); err != nil {
			t.Fatal(err)
		}
		paths[execution] = store.Files(job.Request.ID).Cover
		if err := os.WriteFile(paths[execution], nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for execution, want := range map[string]string{"e1": paths["e1"], "": "", "e3": ""} {
		if got, _, _ := service.LatestShot("w1", execution, "", ""); got != want {
			t.Errorf("%q: %q, want %q", execution, got, want)
		}
	}
}

// The card of a result shows a page of the result, not the one an agent wrote for a moment to measure the others.
func TestLatestShotPassesByAPageThatIsNotInTheResult(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs"), nil)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "index.html"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	service := &Service{Store: store}
	covers := map[string]string{}
	for _, address := range []string{"/index.html", "/zz-check.html?w=390"} {
		job, err := service.Submit(context.Background(), Request{Kind: KindLook, Work: "w1", Page: &Page{Path: address, Width: 390}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Update(job.Request.ID, func(st *State) bool { st.Status, st.Page, st.Tree = StatusDone, &PageSeen{}, "dark"; return true }); err != nil {
			t.Fatal(err)
		}
		covers[address] = store.Files(job.Request.ID).Cover
		if err := os.WriteFile(covers[address], nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tree := range []string{"light", ""} {
		if got, _, ok := service.LatestShot("w1", "", root, tree); ok {
			t.Fatalf("the old page %q was shown for tree %q", got, tree)
		}
	}
	if got, _, _ := service.LatestShot("w1", "", root, "dark"); got != covers["/index.html"] {
		t.Fatalf("the card shows %q", got)
	}
	if got, _, ok := service.LatestShot("w1", "", t.TempDir(), "dark"); !ok || got != covers["/zz-check.html?w=390"] {
		t.Fatalf("no page is in the folder, and the last look is not shown: %q", got)
	}
}

// A check is done once for one content of the copy: the one that goes is never started beside itself, and the one that has ended answers
// until the content changes. What ran in the copy later may have changed what git does not list, so a failure is then checked again, and
// after an installation everything is.
func TestACheckAnswersForTheContentItWasDoneOn(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "jobs"), nil)
	if err != nil {
		t.Fatal(err)
	}
	tree := "t1"
	service := &Service{Store: store, Tree: func(context.Context, string) string { return tree }}
	ask := func(kind Kind, script string) int {
		t.Helper()
		job, err := service.Submit(context.Background(), Request{Kind: kind, Work: "w1", Folder: "/a", Script: script})
		if err != nil {
			t.Fatal(err)
		}
		return job.Request.ID
	}
	end := func(id int, status Status, out Outcome) {
		t.Helper()
		if _, err := store.Update(id, func(st *State) bool { st.Status, st.Outcome = status, out; return true }); err != nil {
			t.Fatal(err)
		}
	}
	same := func(what string, got, want int, equal bool) {
		t.Helper()
		if (got == want) != equal {
			t.Errorf("%s: job %d, the earlier one is %d", what, got, want)
		}
	}
	first := ask(KindCheck, "")
	same("while it goes", ask(KindCheck, ""), first, true)
	tree = "t2"
	same("while it goes, on another content", ask(KindCheck, ""), first, true)
	tree = "t1"
	end(first, StatusDone, Outcome{Tree: "t1"})
	same("passed", ask(KindCheck, ""), first, true)
	same("passed, by another name", ask(KindCheck, "test"), first, false)
	run := ask(KindRun, "build")
	end(run, StatusDone, Outcome{Tree: "t1"})
	same("passed, after a build", ask(KindCheck, ""), first, true)
	same("a run asked for again", ask(KindRun, "build"), run, false)

	tree = "t3"
	failed := ask(KindCheck, "")
	same("on a changed content", failed, first, false)
	end(failed, StatusDone, Outcome{Tree: "t3", ExitCode: 1})
	same("failed", ask(KindCheck, ""), failed, true)
	end(ask(KindRun, "generate"), StatusDone, Outcome{Tree: "t3"})
	again := ask(KindCheck, "")
	same("failed, after a run", again, failed, false)

	for what, out := range map[string]Outcome{"it changed the project": {}, "without the packages": {Tree: "t3", Unprepared: projectdeps.CauseNoNetwork}} {
		end(again, StatusDone, out)
		next := ask(KindCheck, "")
		same(what, next, again, false)
		again = next
	}
	end(again, StatusFailed, Outcome{Tree: "t3", Reason: ReasonInterrupted})
	last := ask(KindCheck, "")
	same("broken off", last, again, false)
	end(last, StatusDone, Outcome{Tree: "t3"})
	end(ask(KindPrepare, ""), StatusDone, Outcome{})
	same("passed, after an installation", ask(KindCheck, ""), last, false)
}

// TestResultShotOnlyOnce proves that a failed capture stays failed across a restart and a changing copy never publishes a picture.
func TestResultShotOnlyOnce(t *testing.T) {
	dir := t.TempDir()
	tree, calls := "dark", 0
	opened := func() *Service {
		store, err := OpenStore(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		return &Service{
			Store: store, Tree: func(context.Context, string) string { return tree },
			Cover: func(_ context.Context, _, file string) error {
				calls++
				switch tree {
				case "dark":
					return errors.New("no browser")
				case "changing":
					tree = "light"
				}
				return os.WriteFile(file, []byte(tree), 0o600)
			},
		}
	}
	for range 2 {
		if opened().TakeShot(t.Context(), "work", "copy", tree) {
			t.Fatal("the failed look left a shot")
		}
	}
	if calls != 1 {
		t.Fatalf("failed look ran %d times", calls)
	}
	tree = "changing"
	if opened().TakeShot(t.Context(), "work", "copy", tree) {
		t.Fatal("a picture of an unstable tree was published")
	}
	s := opened()
	if !s.TakeShot(t.Context(), "work", "copy", tree) || opened().TakeShot(t.Context(), "work", "copy", tree) || calls != 3 {
		t.Fatalf("expected one new look after the change, got %d calls", calls)
	}
	if _, _, ok := s.LatestShot("work", "", "", tree); !ok {
		t.Fatal("the current cover is missing")
	}
	if _, _, ok := s.LatestShot("work", "review", "", ""); ok {
		t.Fatal("automatic look counted as review")
	}
	if jobs, err := s.Store.List(); err != nil || len(jobs) > 0 {
		t.Fatalf("automatic look entered the queue: %+v, %v", jobs, err)
	}
}
