package projectjobs

import (
	"context"
	"path"
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
)

// Service is how the turns and the commands reach the jobs.
type Service struct {
	Store *Store
	// Check says what the dependencies of a copy need now; it reads files and starts nothing long.
	Check func(ctx context.Context, folder string) (Standing, error)
	// Tree names the content of the copy now, "" when it has no name.
	Tree func(ctx context.Context, folder string) string
	// Cover opens the root page for a result outside the queue of participant jobs.
	Cover func(ctx context.Context, folder, file string) error
}

const (
	// AcceptLimit is how long a job waits for the work core before nothing is thought to serve it.
	AcceptLimit = 20 * time.Second
	// prepareWait bounds the wait of a turn for an installation, the queue before it included.
	prepareWait = 12 * time.Minute
	// stopWait bounds the wait for the jobs of a work or of a copy to end; it is longer than stopGrace of the supervisor.
	stopWait = 20 * time.Second

	pollEvery = 200 * time.Millisecond
)

// Submit puts a job into the store. An installation of a copy that is already queued or running is returned instead of a second one, and
// so is a run asked for again on the same content of the copy. A check that goes is never started beside itself, and one that has ended
// answers for the content it was done on.
func (s *Service) Submit(ctx context.Context, r Request) (Job, error) {
	switch r.Kind {
	case KindPrepare:
		return s.Store.add(r, func(jobs []Job) (Job, bool) {
			return lastOf(jobs, func(j Job) bool {
				q := j.Request
				return !j.State.Status.Terminal() && q.Kind == KindPrepare && q.Folder == r.Folder && q.Script == r.Script && q.Dir == r.Dir && (q.Write || !r.Write)
			})
		})
	case KindRun, KindCheck:
		if s.Tree != nil {
			r.Tree = s.Tree(ctx, r.Folder)
		}
		return s.Store.add(r, func(jobs []Job) (Job, bool) {
			if job, ok := lastOf(jobs, func(j Job) bool {
				return sameRun(j.Request, r) && !j.State.Status.Terminal() && !j.State.Stop && (r.Kind == KindCheck || r.Tree != "" && j.Request.Tree == r.Tree)
			}); ok {
				return job, true
			}
			return checked(jobs, r)
		})
	}
	return s.Store.add(r, nil)
}

// Ask submits a job and waits for it as [Service.Await] does. A check that was going on another content of the copy does not answer for
// this one: when it ends in time, the check is asked for once more.
func (s *Service) Ask(ctx context.Context, r Request, limit time.Duration) (Job, error) {
	until := time.Now().Add(limit)
	for again := false; ; again = true {
		asked := time.Now()
		job, err := s.Submit(ctx, r)
		if err != nil {
			return job, err
		}
		going := !job.State.Status.Terminal()
		job, err = s.Await(ctx, job.Request.ID, time.Until(until))
		if err != nil || again || r.Kind != KindCheck || !going || !job.State.Status.Terminal() || !job.Request.At.Before(asked) || job.State.Reason == ReasonNotAccepted {
			return job, err
		}
	}
}

func lastOf(jobs []Job, is func(Job) bool) (Job, bool) {
	for _, job := range slices.Backward(jobs) {
		if is(job) {
			return job, true
		}
	}
	return Job{}, false
}

func sameRun(a, b Request) bool {
	return a.Kind == b.Kind && a.Work == b.Work && a.Folder == b.Folder && a.Script == b.Script && path.Clean(a.Dir) == path.Clean(b.Dir)
}

// checked finds the check that has already ended on the content of the copy r names. What ran in the copy after it may have changed what
// git does not list, a build or the packages: then a check that failed answers no more, and after an installation neither does one that
// passed.
func checked(jobs []Job, r Request) (Job, bool) {
	if r.Kind != KindCheck || r.Tree == "" {
		return Job{}, false
	}
	later := false
	for _, job := range slices.Backward(jobs) {
		st := job.State
		switch {
		case job.Request.Folder != r.Folder:
			continue
		case job.Request.Kind == KindPrepare:
			return Job{}, false
		case sameRun(job.Request, r) && st.Status == StatusDone && st.Unprepared == "" && st.Tree == r.Tree:
			return job, !later || st.ExitCode == 0 && !st.TimedOut
		}
		later = true
	}
	return Job{}, false
}

// Get reads a job of a copy.
func (s *Service) Get(folder string, id int) (Job, error) {
	job, err := s.Store.Get(id)
	if err != nil {
		return Job{}, err
	}
	if job.Request.Folder != folder {
		return Job{}, ErrNotFound
	}
	return job, nil
}

// Await reads the job until it ends or limit passes. A job the work core did not take in time is closed here, before anyone is told so:
// a core that starts later does not run it.
func (s *Service) Await(ctx context.Context, id int, limit time.Duration) (Job, error) {
	until := time.Now().Add(limit)
	for {
		job, err := s.Store.Get(id)
		if err != nil || job.State.Status.Terminal() || !time.Now().Before(until) {
			return job, err
		}
		if job.State.Status == StatusQueued && s.Store.now().Sub(job.Request.At) > AcceptLimit {
			if job, err = s.Store.Update(id, func(st *State) bool {
				if st.Status != StatusQueued {
					return false // the core has taken it meanwhile
				}
				st.Status, st.Reason, st.EndedAt = StatusCancelled, ReasonNotAccepted, s.Store.now()
				return true
			}); err != nil || job.State.Status.Terminal() {
				return job, err
			}
		}
		select {
		case <-ctx.Done():
			return job, ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

// Prepare answers at once whether a turn may use the copy, and asks for its dependencies when they are needed. An installation
// that takes too long, or that nothing serves, does not hold the turn: it goes with the cause.
func (s *Service) Prepare(ctx context.Context, work, folder string) (Readiness, error) {
	jobs, err := s.Store.List()
	if err != nil {
		return Readiness{}, err
	}
	for _, job := range jobs {
		if job.Request.Kind == KindPrepare && job.Request.Folder == folder && !job.State.Status.Terminal() {
			return s.waiting(job), nil
		}
	}
	st, err := s.Check(ctx, folder)
	if err != nil || !st.Need {
		return Readiness{Cause: st.Cause}, err
	}
	if s.keepsBreaking(jobs, folder) {
		return Readiness{Cause: projectdeps.CauseFailed}, nil
	}
	job, err := s.Submit(ctx, Request{Kind: KindPrepare, Work: work, Folder: folder})
	if err != nil {
		return Readiness{}, err
	}
	return s.waiting(job), nil
}

func (s *Service) waiting(job Job) Readiness {
	age := s.Store.now().Sub(job.Request.At)
	if age > prepareWait || job.State.Status == StatusQueued && age > AcceptLimit {
		return Readiness{Cause: projectdeps.CauseTimeout}
	}
	return Readiness{Waiting: true}
}

// keepsBreaking reports a copy whose installations ended without a word of their own again and again: a turn waits for no more.
func (s *Service) keepsBreaking(jobs []Job, folder string) bool {
	broken := 0
	for _, job := range jobs {
		if job.Request.Kind == KindPrepare && job.Request.Folder == folder && job.State.Status == StatusFailed &&
			s.Store.now().Sub(job.State.EndedAt) < projectdeps.RetryAfter {
			broken++
		}
	}
	return broken >= 3
}

// Release ends every job of the work and waits for them, so nothing writes into its copies while they are taken away.
func (s *Service) Release(ctx context.Context, work string) error {
	return s.end(ctx, func(r Request) bool { return r.Work == work })
}

// RunsIn returns the jobs of the copy at dir that are not over: the ones that wait for their turn, run, or left a process running.
func (s *Service) RunsIn(dir string) ([]Job, error) {
	return s.unfinished(func(r Request) bool { return r.Folder == dir })
}

// StopIn ends every job of the copy at dir and returns nil only when none of them has a process any more: what comes next may write
// into the copy alone. Dir is the real path of the copy.
func (s *Service) StopIn(ctx context.Context, dir string) error {
	return s.end(ctx, func(r Request) bool { return r.Folder == dir })
}

func (s *Service) unfinished(of func(Request) bool) ([]Job, error) {
	jobs, err := s.Store.List()
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(jobs, func(j Job) bool { return !of(j.Request) || j.State.Over() }), nil
}

func (s *Service) end(ctx context.Context, of func(Request) bool) error {
	jobs, err := s.unfinished(of)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if _, err := s.Store.Update(job.Request.ID, func(st *State) bool {
			if st.Status.Terminal() {
				return false
			}
			st.Stop = true
			return true
		}); err != nil {
			return err
		}
	}
	for _, job := range jobs {
		if err := s.awaitOver(ctx, job.Request.ID); err != nil {
			return err
		}
	}
	return nil
}

// awaitOver waits until a job that was asked to stop is over. One that still waits for a work core never starts: the core that takes it
// sees the stop first.
func (s *Service) awaitOver(ctx context.Context, id int) error {
	for until := time.Now().Add(stopWait); ; {
		job, err := s.Store.Get(id)
		if err != nil || job.State.Over() {
			return err
		}
		if !time.Now().Before(until) {
			if job.State.Status == StatusQueued {
				return nil
			}
			return errStillRuns
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}
