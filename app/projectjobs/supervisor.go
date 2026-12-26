package projectjobs

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

var errStillRuns = errors.New("projectjobs: a job of the work does not end")

// Supervisor is the part of the work core that starts one process for each job. One supervisor runs for one store.
type Supervisor struct {
	Store *Store
	// Command returns the command that runs a job; the supervisor adds the control channel as file 3 and a process group.
	Command func(id int) *exec.Cmd
	// AwaitExit blocks until the process pid has ended without collecting it, so its group may still be signalled.
	AwaitExit func(pid int) error
	// Sweep ends the processes that still carry the mark of a job and left its group; it is false while one of them lives.
	Sweep func(mark string) bool
	// Tidy takes away what jobs of earlier days left outside the store. It runs once, beside the jobs.
	Tidy   func()
	Logger *slog.Logger

	children map[int]*child
}

type child struct {
	folder string
	kind   Kind
	parent *os.File // closing it tells the job to stop
	pid    int
	closed time.Time
	done   chan struct{}

	mu         sync.Mutex
	collecting bool
}

const (
	supervisorTick = 300 * time.Millisecond
	// stopGrace is how long a job has to take down what it started: the group and what left it.
	stopGrace = 12 * time.Second
	// The programs of the projects are heavy: few run at once on the computer of a person.
	maxPrepare = 2
	maxRuns    = 2
	retention  = 72 * time.Hour
)

// Run serves the jobs until ctx ends, then stops the ones that run.
func (s *Supervisor) Run(ctx context.Context) {
	s.children = map[int]*child{}
	if s.Tidy != nil {
		go s.Tidy()
	}
	tick := time.NewTicker(supervisorTick)
	defer tick.Stop()
	for ctx.Err() == nil {
		s.step(ctx)
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	for _, c := range s.children {
		c.stop()
	}
	for _, c := range s.children {
		select {
		case <-c.done:
		case <-time.After(stopGrace):
			c.kill()
			<-c.done
		}
	}
}

func (s *Supervisor) step(ctx context.Context) {
	for id, c := range s.children {
		select {
		case <-c.done:
			_ = c.parent.Close()
			delete(s.children, id)
		default:
			if !c.closed.IsZero() && time.Since(c.closed) > stopGrace {
				c.kill()
			}
		}
	}
	jobs, err := s.Store.List()
	if err != nil {
		s.Logger.ErrorContext(ctx, "projects: list the jobs", slog.Any("error", err))
		return
	}
	busy := map[string]bool{} // the copies with a job before the one that is looked at
	running := map[bool]int{}
	for _, c := range s.children {
		busy[c.folder] = true
		running[c.kind == KindPrepare]++
	}
	for _, job := range jobs {
		if err := s.advance(job, busy, running); err != nil {
			s.Logger.ErrorContext(ctx, "projects: a job", slog.Int("job", job.Request.ID), slog.Any("error", err))
		}
		if !job.State.Over() {
			busy[job.Request.Folder] = true
		}
	}
}

func (s *Supervisor) advance(job Job, busy map[string]bool, running map[bool]int) error {
	id := job.Request.ID
	end := func(status Status, reason string) error {
		_, err := s.Store.Update(id, func(st *State) bool {
			if st.Status.Terminal() {
				return false
			}
			st.Status, st.Reason, st.EndedAt = status, reason, s.Store.now()
			return true
		})
		return err
	}
	c := s.children[id]
	switch {
	case job.State.Left && c == nil:
		if !s.swept(job) {
			return nil
		}
		_, err := s.Store.Update(id, func(st *State) bool { st.Left = false; return true })
		return err
	case job.State.Status.Terminal():
		if c == nil && s.Store.now().Sub(job.State.EndedAt) > retention {
			return s.Store.remove(id)
		}
		return nil
	case c != nil:
		if job.State.Stop && c.closed.IsZero() {
			c.stop()
		}
		return nil
	case job.State.Status == StatusRunning:
		// Its process belongs to an earlier core, or ended without a word. It holds its lock while it lives.
		release, free, err := s.Store.tryRunLock(id)
		if err != nil || !free {
			return err
		}
		release()
		if !s.swept(job) {
			return nil // what it left may still write into the copy; the next step looks again
		}
		if job.State.Stop {
			return end(StatusCancelled, "")
		}
		return end(StatusFailed, ReasonInterrupted)
	case job.State.Stop:
		return end(StatusCancelled, "")
	}
	if job.State.Status == StatusQueued {
		var err error
		if job, err = s.Store.Update(id, func(st *State) bool {
			if st.Status != StatusQueued {
				return false
			}
			st.Status = StatusAccepted
			return true
		}); err != nil || job.State.Status != StatusAccepted {
			return err // its caller has closed it meanwhile
		}
	}
	prepare, limit := job.Request.Kind == KindPrepare, maxRuns
	if prepare {
		limit = maxPrepare
	}
	if busy[job.Request.Folder] || running[prepare] >= limit {
		return nil
	}
	if _, err := s.Store.Update(id, func(st *State) bool {
		st.Status, st.StartedAt, st.Mark = StatusRunning, s.Store.now(), rand.Text()
		return true
	}); err != nil {
		return err
	}
	if err := s.start(job); err != nil {
		return errors.Join(err, end(StatusFailed, ReasonBroken))
	}
	running[prepare]++
	return nil
}

// swept ends what a job without a process of its own left behind.
func (s *Supervisor) swept(job Job) bool {
	return s.Sweep == nil || job.State.Mark == "" || s.Sweep(job.State.Mark)
}

func (s *Supervisor) start(job Job) error {
	read, write, err := os.Pipe()
	if err != nil {
		return err
	}
	defer func() { _ = read.Close() }()
	cmd := s.Command(job.Request.ID)
	if cmd == nil {
		_ = write.Close()
		return errors.New("project job has no authorized workspace")
	}
	cmd.ExtraFiles = []*os.File{read}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_ = write.Close()
		return err
	}
	c := &child{folder: job.Request.Folder, kind: job.Request.Kind, parent: write, pid: cmd.Process.Pid, done: make(chan struct{})}
	s.children[job.Request.ID] = c
	go c.collect(cmd, s.AwaitExit)
	return nil
}

// stop closes the control channel: the job takes down what it started and ends.
func (c *child) stop() {
	if c.closed.IsZero() {
		c.closed = time.Now()
		_ = c.parent.Close()
	}
}

// kill ends the process of a job that does not stop, unless its number may already belong to another one.
func (c *child) kill() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.collecting {
		_ = syscall.Kill(-c.pid, syscall.SIGKILL)
	}
}

func (c *child) collect(cmd *exec.Cmd, await func(pid int) error) {
	_ = await(c.pid)
	c.mu.Lock()
	c.collecting = true
	c.mu.Unlock()
	_ = cmd.Wait()
	close(c.done)
}

// RunJob does one job in this process, which the supervisor started: parent is its control channel, whose end stops the work.
func RunJob(ctx context.Context, store *Store, worker Worker, id int, parent io.Reader) error {
	release, ok, err := store.tryRunLock(id)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("projectjobs: another process runs the job")
	}
	defer release()
	job, err := store.Get(id)
	if err != nil {
		return err
	}
	if job.State.Status != StatusRunning {
		return errors.New("projectjobs: the job was not started by the work core")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		_, _ = io.Copy(io.Discard, parent)
		cancel()
	}()
	files := store.Files(id)
	files.Mark = job.State.Mark
	out := worker.Do(ctx, job.Request, files)
	stopped := ctx.Err() != nil
	_, err = store.Update(id, func(st *State) bool {
		st.Outcome, st.EndedAt = out, store.now()
		switch {
		case stopped && st.Stop:
			st.Status = StatusCancelled
		case stopped:
			st.Status, st.Reason = StatusFailed, ReasonInterrupted
		case out.Reason != "":
			st.Status = StatusFailed
		default:
			st.Status = StatusDone
		}
		return true
	})
	return err
}
