package projectjobs

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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
		Store: r.service.Store, Logger: slog.New(slog.DiscardHandler),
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
	job, err := r.service.Submit(req)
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
	read, err := service.Submit(Request{Kind: KindRun, Work: "w1", Folder: "/a"})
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
