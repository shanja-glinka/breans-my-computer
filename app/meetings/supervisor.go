package meetings

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/meetingv1"
)

// Supervisor is the part of the work core that confirms queued jobs, runs each one in a process of its own group and brings
// back the meetings an earlier core left behind. One supervisor runs for one store.
type Supervisor struct {
	Store *Store
	// Command returns the command that runs a job. The supervisor adds the control channel as file 3 and a process group.
	Command func(id int) *exec.Cmd
	// BasisValid reports whether the owner's link of a meeting of a Work still stands; it is asked before a meeting is entered
	// or returned to, never of a running one. A meeting of a personal conversation has its basis checked at entry alone. An
	// error changes nothing until a later look.
	BasisValid func(ctx context.Context, r Request) (bool, error)
	// Unready names why this computer cannot run a job of the kind now, one of the Reason constants; empty when it can.
	Unready func(k Kind) string
	// AwaitExit blocks until the process pid has ended, without collecting it, so a signal to its group then reaches only
	// what the process started. Nil or an error leaves alone what a finished job started.
	AwaitExit func(pid int) error
	Logger    *slog.Logger
	// Tick is how often the store is looked at, Grace how long a job has to finish when the core stops.
	Tick, Grace time.Duration

	children map[int]*child
	// swept holds the finished jobs whose sound is dropped (zero) or is to be dropped again after the time.
	swept map[int]time.Time
}

type child struct {
	kind   Kind
	parent *os.File // closing it tells the job that its core is gone
	pid    int
	done   chan struct{}

	mu         sync.Mutex
	collecting bool // Wait has begun or is about to: the PID may be given away, so it is not signalled any more
}

// kill kills the group of a job unless its collection has begun, and reports whether it did.
func (c *child) kill() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.collecting {
		return false
	}
	killGroup(c.pid)
	return true
}

// collect waits for the process of a job, then ends what is left of its group; a process that cannot be watched is ended at
// once, while the PID is still its own. Nothing is signalled once Wait has begun.
func (c *child) collect(cmd *exec.Cmd, await func(pid int) error) {
	if await != nil {
		_ = await(c.pid)
	}
	c.mu.Lock()
	if await != nil {
		killGroup(c.pid) // nothing of a finished job stays behind
	}
	c.collecting = true
	c.mu.Unlock()
	_ = cmd.Wait()
	close(c.done)
}

// The limits of the queue.
const (
	maxMeetings = 2
	maxFiles    = 1
	maxAttempts = 3

	cleanupRetry = time.Minute
	// resumeWindow is how long after its last sign of life a meeting is still worth returning to.
	resumeWindow  = 10 * time.Minute
	retention     = 30 * 24 * time.Hour
	stagingExpiry = 24 * time.Hour

	supervisorTick  = 500 * time.Millisecond
	supervisorGrace = 7 * time.Second // the core is killed ten seconds after it is asked to stop
)

// Run works until ctx ends, then tells every job to finish and kills what does not.
func (s *Supervisor) Run(ctx context.Context) {
	if s.Logger == nil {
		s.Logger = slog.New(slog.DiscardHandler)
	}
	tick := s.Tick
	if tick <= 0 {
		tick = supervisorTick
	}
	s.children, s.swept = map[int]*child{}, map[int]time.Time{}
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for ctx.Err() == nil {
		s.step(ctx)
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	s.shutdown()
}

func (s *Supervisor) step(ctx context.Context) {
	for id, c := range s.children {
		select {
		case <-c.done:
			_ = c.parent.Close()
			delete(s.children, id)
		default:
		}
	}
	jobs, err := s.Store.List()
	if err != nil {
		s.Logger.ErrorContext(ctx, "meetings: list", slog.Any("error", err))
		return
	}
	now := s.Store.now()
	meetings := 0
	for _, job := range jobs {
		if job.Request.Kind == KindMeeting && !job.State.Status.Terminal() && job.State.Status != StatusQueued {
			meetings++
		}
	}
	for _, job := range jobs {
		if ctx.Err() != nil {
			return
		}
		var err error
		switch id := job.Request.ID; {
		case s.children[id] != nil: // its own process looks after it
		case job.State.Status.Terminal():
			err = s.sweep(job, now)
		case job.State.Status == StatusQueued:
			var taken Job
			taken, err = s.confirm(job, now, meetings)
			if job.Request.Kind == KindMeeting && taken.State.Status == StatusAccepted {
				meetings++
				job = taken
				if err == nil {
					err = s.start(ctx, job, now)
				}
			}
		default:
			err = s.start(ctx, job, now)
		}
		if err != nil {
			s.Logger.ErrorContext(ctx, "meetings: job", slog.Int("job", job.Request.ID), slog.Any("error", err))
		}
	}
	s.Store.dropStaging(now.Add(-stagingExpiry))
}

// confirm takes a queued job: the command that created it waits for this.
func (s *Supervisor) confirm(job Job, now time.Time, meetings int) (Job, error) {
	unready := ""
	if s.Unready != nil && job.State.Status == StatusQueued {
		unready = s.Unready(job.Request.Kind)
	}
	return s.Store.Update(job.Request.ID, func(st *State) bool {
		if st.Status != StatusQueued {
			return false
		}
		switch {
		case !s.Store.now().Before(job.Request.AcceptBy): // read under the lock: the command has given up
			st.Status, st.Reason = StatusCancelled, ReasonNoCore
		case unready != "":
			st.Status, st.Reason = StatusRefused, unready
		case job.Request.Kind == KindMeeting && meetings >= maxMeetings:
			st.Status, st.Reason = StatusRefused, ReasonLimit
		default:
			st.Status, st.UpdatedAt = StatusAccepted, now
		}
		return true
	})
}

// start runs a confirmed job, or returns to one an earlier process left, when the rules still allow it.
func (s *Supervisor) start(ctx context.Context, job Job, now time.Time) error {
	id, meeting := job.Request.ID, job.Request.Kind == KindMeeting
	running := 0
	for _, c := range s.children {
		if c.kind == job.Request.Kind {
			running++
		}
	}
	// The process of an earlier core keeps the lock until it is gone: a second one never starts beside it.
	release, free, err := s.Store.TryRunLock(id)
	if err != nil || !free {
		return err
	}
	locked := true
	unlock := func() {
		if locked {
			release()
			locked = false
		}
	}
	defer unlock()
	commands, err := s.Store.Commands(id)
	if err != nil {
		return err
	}
	finish := func(change func(*State)) error {
		_, err := s.Store.Update(id, func(st *State) bool { change(st); return true })
		return err
	}
	if op := commanded(commands); op != "" {
		return finish(func(st *State) { stopped(st, op) })
	}
	if meeting && now.Sub(job.State.UpdatedAt) > resumeWindow {
		return finish(func(st *State) { st.Status, st.Reason = StatusFailed, ReasonInterrupted })
	}
	if limit := map[Kind]int{KindMeeting: maxMeetings, KindFile: maxFiles}[job.Request.Kind]; running >= limit {
		return nil
	}
	if job.State.Attempts >= maxAttempts {
		return finish(func(st *State) { st.Status, st.Reason = StatusFailed, ReasonInterrupted })
	}
	if ok, err := s.basis(ctx, job); err != nil {
		return err
	} else if !ok {
		return finish(func(st *State) {
			stopped(st, "")
			st.Reason = ReasonRevoked
		})
	}
	if !meeting && job.State.Attempts > 0 {
		// A transcription starts again from the beginning.
		if err := s.Store.dropTranscript(id); err != nil {
			return err
		}
	}
	if _, err := s.Store.Update(id, func(st *State) bool {
		st.Attempts++
		if st.Status != StatusAccepted {
			st.Status = StatusInterrupted
		}
		if !meeting {
			st.Utterances = 0
		}
		return true
	}); err != nil {
		return err
	}
	unlock()
	return s.spawn(job)
}

func (s *Supervisor) spawn(job Job) error {
	id := job.Request.ID
	fail := func(err error) error {
		_, uerr := s.Store.Update(id, func(st *State) bool {
			st.Status, st.Reason = StatusFailed, ReasonEngineFailed
			return true
		})
		if uerr != nil {
			return uerr
		}
		return err
	}
	read, write, err := os.Pipe()
	if err != nil {
		return fail(err)
	}
	defer func() { _ = read.Close() }()
	cmd := s.Command(id)
	cmd.ExtraFiles = []*os.File{read}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_ = write.Close()
		return fail(err)
	}
	c := &child{kind: job.Request.Kind, parent: write, pid: cmd.Process.Pid, done: make(chan struct{})}
	s.children[id] = c
	go c.collect(cmd, s.AwaitExit)
	return nil
}

func killGroup(pid int) { _ = syscall.Kill(-pid, syscall.SIGKILL) }

func (s *Supervisor) basis(ctx context.Context, job Job) (bool, error) {
	if s.BasisValid == nil || job.Request.Kind != KindMeeting {
		return true, nil
	}
	if _, work := meetingv1.WorkOf(job.Request.Scope); !work {
		return true, nil
	}
	return s.BasisValid(ctx, job.Request)
}

// sweep drops the sound of a finished job, and the job itself once its time is over.
func (s *Supervisor) sweep(job Job, now time.Time) error {
	id := job.Request.ID
	expired := !job.State.EndedAt.IsZero() && now.Sub(job.State.EndedAt) > retention
	if next, done := s.swept[id]; done && !expired && (next.IsZero() || now.Before(next)) {
		return nil
	}
	release, free, err := s.Store.TryRunLock(id)
	if err != nil || !free {
		return err
	}
	defer release()
	if expired {
		return s.Store.Remove(id)
	}
	if err := s.Store.cleanUp(job); err != nil {
		s.swept[id] = now.Add(cleanupRetry)
		return err
	}
	s.swept[id] = time.Time{}
	return nil
}

func (s *Supervisor) shutdown() {
	for _, c := range s.children {
		_ = c.parent.Close()
	}
	grace := s.Grace
	if grace <= 0 {
		grace = supervisorGrace
	}
	deadline := time.NewTimer(grace)
	defer deadline.Stop()
	expired := false
	for _, c := range s.children {
		if !expired {
			select {
			case <-c.done:
				continue
			case <-deadline.C:
				expired = true
			}
		}
		// A process that cannot be signalled any more ends by its closed channel; the core does not wait for it.
		if c.kill() {
			<-c.done
		}
	}
}
