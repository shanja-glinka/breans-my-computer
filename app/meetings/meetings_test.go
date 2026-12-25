package meetings_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/meetingv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/meetings"
)

// The process of a job in these tests is the test binary itself, started by the supervisor as the work core starts the
// program: the lock, the control channel and the process group are the real ones; only the engine is a stand-in.
const (
	envStore  = "MEETINGS_TEST_STORE"
	envJob    = "MEETINGS_TEST_JOB"
	envEngine = "MEETINGS_TEST_ENGINE"
)

func TestMain(m *testing.M) {
	root := os.Getenv(envStore)
	if root == "" {
		os.Exit(m.Run())
	}
	store, err := meetings.OpenStore(root, nil)
	if err != nil {
		os.Exit(1)
	}
	id, _ := strconv.Atoi(os.Getenv(envJob))
	runner := &meetings.Runner{
		Store: store, Engine: fakeEngine{stubborn: os.Getenv(envEngine) == "stubborn", stopped: os.Getenv(envEngine) == "stopped"}, Parent: os.NewFile(3, "core"),
		Poll: 10 * time.Millisecond, StopWait: 200 * time.Millisecond,
		Abandon: func() {
			if syscall.Getpgrp() == os.Getpid() {
				_ = syscall.Kill(0, syscall.SIGKILL)
			}
		},
	}
	if err := runner.Run(context.Background(), id); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

// fakeEngine gets in, says one line and stays until it is told to leave. A stubborn one starts a program of its own and
// ignores both the end of its context and the commands. A stopped one reads the stop phrase in the chat and then, like the
// real engine recognising the rest of the sound, does not report the end.
type fakeEngine struct{ stubborn, stopped bool }

func (f fakeEngine) Meeting(ctx context.Context, r meetings.MeetingRequest, c <-chan meetings.Control, s meetings.Sink) error {
	if err := os.WriteFile(filepath.Join(r.AudioDir, "chunk.wav"), []byte("sound"), 0o600); err != nil {
		return err
	}
	if err := s.Phase(meetings.PhaseInMeeting, ""); err != nil {
		return err
	}
	if err := s.Utterance(meetings.Utterance{Start: 1, End: 2, Speaker: "Анна", Text: "решили выпустить в пятницу"}); err != nil {
		return err
	}
	if f.stubborn {
		child := exec.Command("sleep", "60") // stays in the group of the job
		if err := child.Start(); err != nil {
			return err
		}
		pid := []byte(strconv.Itoa(child.Process.Pid))
		if err := os.WriteFile(filepath.Join(filepath.Dir(r.AudioDir), "grandchild"), pid, 0o600); err != nil {
			return err
		}
		time.Sleep(time.Minute)
		return nil
	}
	if f.stopped {
		if err := s.Utterance(meetings.Utterance{Speaker: "Борис", Text: "Стоп, конспект!", Chat: true}); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c:
		return s.Phase(meetings.PhaseEnded, meetings.ReasonLeft)
	}
}

func (fakeEngine) Transcribe(_ context.Context, r meetings.FileRequest, s meetings.Sink) error {
	data, err := os.ReadFile(r.Path)
	if err != nil {
		return err
	}
	return s.Utterance(meetings.Utterance{Text: string(data)})
}

// parse reads "https://meet.example/<room>"; the form "/j/<room>" names the same room.
func parse(raw string) (meetings.Meeting, error) {
	rest, ok := strings.CutPrefix(raw, "https://meet.example/")
	if rest = strings.TrimSuffix(rest, "/"); !ok || rest == "" {
		return meetings.Meeting{}, errors.New("not a meeting")
	}
	return meetings.Meeting{Platform: "example", Room: "example:" + strings.TrimPrefix(rest, "j/"), Link: "https://meet.example/" + rest}, nil
}

type fixture struct {
	t       *testing.T
	store   *meetings.Store
	service *meetings.Service
	engine  string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	store, err := meetings.OpenStore(filepath.Join(t.TempDir(), "meetings"), nil)
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{t: t, store: store, service: &meetings.Service{Store: store, Parse: parse, AckTimeout: 5 * time.Second, Poll: 10 * time.Millisecond}}
}

func (f *fixture) root() string { return filepath.Dir(f.store.JobDir(1)) }

func (f *fixture) command(id int) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), envStore+"="+f.root(), envJob+"="+strconv.Itoa(id), envEngine+"="+f.engine)
	return cmd
}

// core runs a supervisor until the returned function stops it, as the stop of the work core does.
func (f *fixture) core(basis func(context.Context, meetings.Request) (bool, error)) func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&meetings.Supervisor{Store: f.store, Command: f.command, BasisValid: basis, Tick: 10 * time.Millisecond, Grace: 3 * time.Second}).Run(ctx)
	}()
	stop := func() { cancel(); <-done }
	f.t.Cleanup(stop)
	return stop
}

func (f *fixture) wait(id int, what string, ok func(meetings.Job) bool) meetings.Job {
	f.t.Helper()
	var job meetings.Job
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		var err error
		if job, err = f.store.Load(id); err == nil && ok(job) {
			return job
		}
	}
	f.t.Fatalf("job %d never became %s: %+v", id, what, job.State)
	return job
}

func status(s meetings.Status) func(meetings.Job) bool {
	return func(j meetings.Job) bool { return j.State.Status == s }
}

// caller is a caller of scope whose owner wrote the meetings named, a minute ago.
func caller(scope string, rooms ...string) meetings.Caller {
	c := meetings.Caller{Scope: scope}
	for _, room := range rooms {
		c.Links = append(c.Links, written(room, "m-"+room, time.Now().Add(-time.Minute)))
	}
	return c
}

// written is a link of a message of the owner.
func written(room, message string, at time.Time) meetingv1.Link {
	return meetingv1.Link{URL: "https://meet.example/" + room, Message: message, At: at}
}

func reason(err error) string {
	if r, ok := errors.AsType[*meetings.Refusal](err); ok {
		return r.Reason
	}
	return fmt.Sprint(err)
}

func TestJoinNeedsAConfirmedScopeAndALinkOfTheOwner(t *testing.T) {
	f := newFixture(t)
	for name, c := range map[string]struct {
		caller meetings.Caller
		link   string
		want   string
	}{
		"no scope":                 {caller("", "a"), "https://meet.example/a", meetings.ReasonNoScope},
		"a scope of its own words": {caller("team:1", "a"), "https://meet.example/a", meetings.ReasonNoScope},
		"no link of the owner":     {caller("work:w1"), "https://meet.example/a", meetings.ReasonNotOwnerLink},
		"another meeting":          {caller("work:w1", "b"), "https://meet.example/a", meetings.ReasonNotOwnerLink},
		"not a meeting":            {caller("work:w1", "a"), "https://elsewhere.example/a", meetings.ReasonBadLink},
	} {
		if _, err := f.service.Join(context.Background(), c.caller, c.link, ""); reason(err) != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
	if jobs, err := f.store.List(); err != nil || len(jobs) != 0 {
		t.Fatalf("a refused join left a job: %v %v", jobs, err)
	}
}

func TestAJoinNoCoreConfirmsIsWithdrawnAndNeverRuns(t *testing.T) {
	f := newFixture(t)
	f.service.AckTimeout = 30 * time.Millisecond
	job, err := f.service.Join(context.Background(), caller("work:w1", "a"), "https://meet.example/a", "")
	if err != nil || job.State.Status != meetings.StatusCancelled || job.State.Reason != meetings.ReasonNoCore {
		t.Fatalf("%+v %v", job.State, err)
	}
	f.core(nil)
	time.Sleep(100 * time.Millisecond)
	if got, err := f.store.Load(job.Request.ID); err != nil || got.State.Status != meetings.StatusCancelled || got.State.Attempts != 0 {
		t.Fatalf("a later core ran the withdrawn job: %+v %v", got.State, err)
	}
}

func TestAMeetingBelongsToItsScopeAndHasOneBot(t *testing.T) {
	f := newFixture(t)
	f.core(nil)
	ctx, mine, other := context.Background(), caller("work:w1", "a", "j/a", "b", "c"), caller("personal:c1:a1", "a")
	first, err := f.service.Join(ctx, mine, "https://meet.example/a", "Секретарь")
	if err != nil || first.State.Status.Terminal() {
		t.Fatalf("%+v %v", first.State, err)
	}
	f.wait(first.Request.ID, "in meeting", status(meetings.StatusInMeeting))
	if again, err := f.service.Join(ctx, mine, "https://meet.example/a/", ""); err != nil || again.Request.ID != first.Request.ID {
		t.Fatalf("a repeated link made another bot: %+v %v", again.Request, err)
	}
	// Another form of the link of the same room makes no second bot either.
	if again, err := f.service.Join(ctx, mine, "https://meet.example/j/a", ""); err != nil || again.Request.ID != first.Request.ID {
		t.Fatalf("another form of the link made another bot: %+v %v", again.Request, err)
	}
	if _, err := f.service.Join(ctx, other, "https://meet.example/a", ""); reason(err) != meetings.ReasonLinkBusy {
		t.Fatalf("a second bot for another scope: %v", err)
	}
	for name, err := range map[string]error{
		"get":   second(f.service.Get(other, first.Request.ID)),
		"leave": second(f.service.Leave(other, first.Request.ID)),
	} {
		if !errors.Is(err, meetings.ErrNotFound) {
			t.Errorf("%s of another scope: %v", name, err)
		}
	}
	if jobs, err := f.service.List(other); err != nil || len(jobs) != 0 {
		t.Fatalf("another scope lists the job: %v %v", jobs, err)
	}
	// Whose a job is decides before its state is read.
	broken := f.request(meetings.Request{Kind: meetings.KindFile, Scope: "work:w1"})
	if err := os.WriteFile(filepath.Join(f.store.JobDir(broken), "state.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Get(other, broken); !errors.Is(err, meetings.ErrNotFound) {
		t.Errorf("another scope learns that the state does not read: %v", err)
	}
	// Two meetings run at once; a third is refused with the cause.
	next, err := f.service.Join(ctx, mine, "https://meet.example/b", "")
	if err != nil || next.State.Status.Terminal() {
		t.Fatalf("second meeting: %+v %v", next.State, err)
	}
	third, err := f.service.Join(ctx, mine, "https://meet.example/c", "")
	if err != nil || third.State.Status != meetings.StatusRefused || third.State.Reason != meetings.ReasonLimit {
		t.Fatalf("third meeting: %+v %v", third.State, err)
	}
	if _, err := f.service.Leave(mine, first.Request.ID); err != nil {
		t.Fatal(err)
	}
	done := f.wait(first.Request.ID, "done", status(meetings.StatusDone))
	if done.State.Reason != meetings.ReasonLeft {
		t.Fatalf("reason %q", done.State.Reason)
	}
	if lines, err := f.store.Transcript(first.Request.ID); err != nil || len(lines) != 1 || lines[0].Speaker != "Анна" {
		t.Fatalf("transcript %+v %v", lines, err)
	}
	if _, err := os.Stat(filepath.Join(f.store.JobDir(first.Request.ID), "audio")); !os.IsNotExist(err) {
		t.Fatalf("the sound of a finished meeting stays: %v", err)
	}
	for _, path := range []string{f.root(), f.store.JobDir(first.Request.ID), filepath.Join(f.store.JobDir(first.Request.ID), "transcript.jsonl"), filepath.Join(f.store.JobDir(first.Request.ID), "state.json")} {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s is open to others: %v %v", path, st.Mode(), err)
		}
	}
}

func second[T any](_ T, err error) error { return err }

// request creates a queued job no command waits for.
func (f *fixture) request(r meetings.Request) int {
	f.t.Helper()
	var job meetings.Job
	if err := f.store.Exclusive(func() (err error) {
		job, err = f.store.Create(r, nil)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return job.Request.ID
}

// TestAQueuedJobIsNeverTakenAfterItsCommandGaveUp: the command is gone before it could withdraw the job.
func TestAQueuedJobIsNeverTakenAfterItsCommandGaveUp(t *testing.T) {
	f := newFixture(t)
	id := f.request(meetings.Request{Kind: meetings.KindMeeting, Scope: "work:w1", Link: "https://meet.example/a", AcceptBy: time.Now()})
	f.core(nil)
	got := f.wait(id, "over", func(j meetings.Job) bool { return j.State.Status.Terminal() })
	if got.State.Status != meetings.StatusCancelled || got.State.Reason != meetings.ReasonNoCore || got.State.Attempts != 0 {
		t.Fatalf("%+v", got.State)
	}
}

// TestAStopOfAParticipantIsKeptAtOnceAndNeedsANewMessageToUndo: the stop is on disk while the engine is still busy, and the
// meeting is entered again only by a newer message of the owner.
func TestAStopOfAParticipantIsKeptAtOnceAndNeedsANewMessageToUndo(t *testing.T) {
	f := newFixture(t)
	f.engine = "stopped"
	stop := f.core(nil)
	ctx, mine := context.Background(), caller("personal:c1:a1", "a")
	job, err := f.service.Join(ctx, mine, "https://meet.example/a", "")
	if err != nil {
		t.Fatal(err)
	}
	id := job.Request.ID
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		commands, err := f.store.Commands(id)
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("the stop is not kept: %v %v", commands, err)
		}
		if len(commands) == 1 && commands[0].Op == meetings.CommandStop {
			break
		}
	}
	stop()
	if got := f.wait(id, "done", status(meetings.StatusDone)); got.State.Reason != meetings.ReasonStopped {
		t.Fatalf("%+v", got.State)
	}
	f.engine = ""
	f.core(nil)
	if _, err := f.service.Join(ctx, mine, "https://meet.example/a", ""); reason(err) != meetings.ReasonHalted {
		t.Fatalf("the old message brought the bot back: %v", err)
	}
	// Another message that is older than the stop, as another conversation may hold, is no new wish either.
	older := meetings.Caller{Scope: "personal:c2:a1", Links: []meetingv1.Link{written("a", "m0", time.Now().Add(-time.Hour))}}
	if _, err := f.service.Join(ctx, older, "https://meet.example/a", ""); reason(err) != meetings.ReasonHalted {
		t.Fatalf("an older message brought the bot back: %v", err)
	}
	mine.Links = []meetingv1.Link{written("a", "m-new", time.Now().Add(time.Second))}
	again, err := f.service.Join(ctx, mine, "https://meet.example/a", "")
	if err != nil || again.Request.ID == id || again.State.Status.Terminal() {
		t.Fatalf("a newer message: %+v %v", again, err)
	}
}

func TestAStoppedCoreLeavesAMeetingThatTheNextOneReturnsTo(t *testing.T) {
	f := newFixture(t)
	stop := f.core(nil)
	mine := caller("work:w1", "a")
	job, err := f.service.Join(context.Background(), mine, "https://meet.example/a", "")
	if err != nil {
		t.Fatal(err)
	}
	id := job.Request.ID
	f.wait(id, "in meeting", status(meetings.StatusInMeeting))
	stop()
	if got, err := f.store.Load(id); err != nil || got.State.Status != meetings.StatusInterrupted {
		t.Fatalf("after the stop: %+v %v", got.State, err)
	}
	if running, err := f.store.Running(id); err != nil || running {
		t.Fatalf("the process of the job outlived its core: %v %v", running, err)
	}
	if _, err := os.Stat(filepath.Join(f.store.JobDir(id), "audio", "chunk.wav")); err != nil {
		t.Fatalf("the sound not recognised yet was dropped: %v", err)
	}
	f.core(nil)
	f.wait(id, "back in the meeting", func(j meetings.Job) bool {
		return j.State.Status == meetings.StatusInMeeting && j.State.Attempts == 2 && j.State.Utterances == 2
	})
	lines, err := f.store.Transcript(id)
	if err != nil || len(lines) != 3 || !lines[1].Gap {
		t.Fatalf("the break is not marked: %+v %v", lines, err)
	}
	if _, err := f.service.Leave(mine, id); err != nil {
		t.Fatal(err)
	}
	f.wait(id, "done", status(meetings.StatusDone))
}

func TestAnInterruptedMeetingIsNotReturnedToTooLateOrWithoutItsBasis(t *testing.T) {
	for name, c := range map[string]struct {
		age    time.Duration
		basis  bool
		leave  bool
		stop   bool
		status meetings.Status
		reason string
	}{
		"too late":       {age: 11 * time.Minute, basis: true, status: meetings.StatusFailed, reason: meetings.ReasonInterrupted},
		"basis is gone":  {basis: false, status: meetings.StatusDone, reason: meetings.ReasonRevoked},
		"asked to leave": {basis: true, leave: true, status: meetings.StatusDone, reason: meetings.ReasonLeft},
		"stopped":        {basis: true, stop: true, status: meetings.StatusDone, reason: meetings.ReasonStopped},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			var job meetings.Job
			err := f.store.Exclusive(func() (err error) {
				job, err = f.store.Create(meetings.Request{Kind: meetings.KindMeeting, Scope: "work:w1", Link: "https://meet.example/a"}, nil)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.Update(job.Request.ID, func(st *meetings.State) bool {
				st.Status, st.Attempts, st.JoinedAt, st.UpdatedAt = meetings.StatusInterrupted, 1, time.Now().Add(-time.Hour), time.Now().Add(-c.age)
				return true
			}); err != nil {
				t.Fatal(err)
			}
			for op, asked := range map[string]bool{meetings.CommandLeave: c.leave, meetings.CommandStop: c.stop} {
				if !asked {
					continue
				}
				if err := f.store.Command(job.Request.ID, op); err != nil {
					t.Fatal(err)
				}
			}
			f.core(func(context.Context, meetings.Request) (bool, error) { return c.basis, nil })
			got := f.wait(job.Request.ID, "over", func(j meetings.Job) bool { return j.State.Status.Terminal() })
			if got.State.Status != c.status || got.State.Reason != c.reason || got.State.Attempts != 1 {
				t.Fatalf("%+v", got.State)
			}
		})
	}
}

// TestAStoppedMeetingOfAWorkNeedsALaterMessageOfThatWork: the messages of a Work carry no time, their order does; another
// Work is an assignment of its own.
func TestAStoppedMeetingOfAWorkNeedsALaterMessageOfThatWork(t *testing.T) {
	f := newFixture(t)
	f.core(nil)
	ctx := context.Background()
	wrote := func(scope, message string, seq int64) meetings.Caller {
		link := written("a", message, time.Time{})
		link.Seq = seq
		return meetings.Caller{Scope: scope, Links: []meetingv1.Link{link}}
	}
	job, err := f.service.Join(ctx, wrote("work:w1", "m5", 5), "https://meet.example/a", "")
	if err != nil {
		t.Fatal(err)
	}
	f.wait(job.Request.ID, "in meeting", status(meetings.StatusInMeeting))
	if _, err := f.service.Leave(wrote("work:w1", "m5", 5), job.Request.ID); err != nil {
		t.Fatal(err)
	}
	f.wait(job.Request.ID, "done", status(meetings.StatusDone))
	for _, old := range []meetings.Caller{wrote("work:w1", "m5", 5), wrote("work:w1", "m2", 2)} {
		if _, err := f.service.Join(ctx, old, "https://meet.example/a", ""); reason(err) != meetings.ReasonHalted {
			t.Fatalf("%s brought the bot back: %v", old.Links[0].Message, err)
		}
	}
	for _, next := range []meetings.Caller{wrote("work:w2", "m2", 2), wrote("work:w1", "m9", 9)} {
		again, err := f.service.Join(ctx, next, "https://meet.example/a", "")
		if err != nil || again.Request.ID == job.Request.ID || again.State.Status.Terminal() {
			t.Fatalf("%s of %s: %+v %v", next.Links[0].Message, next.Scope, again, err)
		}
		f.wait(again.Request.ID, "in meeting", status(meetings.StatusInMeeting))
		if _, err := f.service.Leave(next, again.Request.ID); err != nil {
			t.Fatal(err)
		}
		f.wait(again.Request.ID, "done", status(meetings.StatusDone))
	}
}

// TestARunningMeetingGoesOnWithoutItsBasis: the basis is asked before a meeting is entered or returned to, not after.
func TestARunningMeetingGoesOnWithoutItsBasis(t *testing.T) {
	f := newFixture(t)
	var gone atomic.Bool
	var asked atomic.Int32
	f.core(func(context.Context, meetings.Request) (bool, error) {
		asked.Add(1)
		return !gone.Load(), nil
	})
	job, err := f.service.Join(context.Background(), caller("work:w1", "a"), "https://meet.example/a", "")
	if err != nil {
		t.Fatal(err)
	}
	f.wait(job.Request.ID, "in meeting", status(meetings.StatusInMeeting))
	gone.Store(true)
	time.Sleep(300 * time.Millisecond) // many ticks of the core
	got, err := f.store.Load(job.Request.ID)
	if err != nil || got.State.Status != meetings.StatusInMeeting || asked.Load() != 1 {
		t.Fatalf("asked %d times: %+v %v", asked.Load(), got.State, err)
	}
	if commands, err := f.store.Commands(job.Request.ID); err != nil || len(commands) != 0 {
		t.Fatalf("%v %v", commands, err)
	}
}

// TestAJobThatDoesNotStopKillsItsOwnGroup is the crash of the core: nobody is left to kill the job, so the closing of the
// control channel alone must leave no process behind.
func TestAJobThatDoesNotStopKillsItsOwnGroup(t *testing.T) {
	f := newFixture(t)
	f.engine = "stubborn"
	var job meetings.Job
	if err := f.store.Exclusive(func() (err error) {
		job, err = f.store.Create(meetings.Request{Kind: meetings.KindMeeting, Scope: "work:w1", Link: "https://meet.example/a"}, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := f.command(job.Request.ID)
	cmd.ExtraFiles, cmd.SysProcAttr = []*os.File{read}, &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = read.Close()
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	pidFile := filepath.Join(f.store.JobDir(job.Request.ID), "grandchild")
	var pid int
	for deadline := time.Now().Add(10 * time.Second); pid == 0 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		data, _ := os.ReadFile(pidFile)
		pid, _ = strconv.Atoi(string(data))
	}
	if pid == 0 {
		t.Fatal("the job did not start its program")
	}
	_ = write.Close() // the core is gone
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the job stayed without its core")
	}
	for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("an orphan of the job is left: %d", pid)
		}
	}
	if got, err := f.store.Load(job.Request.ID); err != nil || got.State.Status != meetings.StatusInterrupted {
		t.Fatalf("%+v %v", got.State, err)
	}
}

func TestARecordingIsQueuedTranscribedAndDropped(t *testing.T) {
	f := newFixture(t)
	f.core(nil)
	mine := caller("work:w1")
	job, err := f.service.Transcribe(context.Background(), mine, "call.m4a", ".m4a", strings.NewReader("первая строка\n--- конец записи ---"))
	if err != nil {
		t.Fatal(err)
	}
	done := f.wait(job.Request.ID, "done", status(meetings.StatusDone))
	if done.State.Utterances != 1 {
		t.Fatalf("%+v", done.State)
	}
	lines, err := f.store.Transcript(job.Request.ID)
	if err != nil || len(lines) != 1 || strings.ContainsAny(lines[0].Text, "\r\n") {
		t.Fatalf("speech must stay in one line: %+v %v", lines, err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(f.store.JobDir(job.Request.ID), "input.m4a")); os.IsNotExist(err) {
			break
		} else if time.Now().After(deadline) {
			t.Fatal("the copy of the recording stays")
		}
	}
}

func TestAShownLinkCarriesNoPassword(t *testing.T) {
	if meetings.SafeLink("https://zoom.example/wc/1/join?pwd=secret") != "https://zoom.example/wc/1/join" {
		t.Fatal("the password stays in the shown link")
	}
}
