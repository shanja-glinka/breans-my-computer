package projectjobs

import (
	"context"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
)

// Service is how the turns and the commands reach the jobs.
type Service struct {
	Store *Store
	// Check says what the dependencies of a copy need now; it reads files and starts nothing long.
	Check func(ctx context.Context, folder string) (Standing, error)
}

const (
	// AcceptLimit is how long a job waits for the work core before nothing is thought to serve it.
	AcceptLimit = 20 * time.Second
	// prepareWait bounds the wait of a turn for an installation, the queue before it included.
	prepareWait = 12 * time.Minute
	// stopWait bounds the wait for the jobs of a work to end before its copies are taken away.
	stopWait = 15 * time.Second

	pollEvery = 200 * time.Millisecond
)

// Submit puts a job into the store. An installation of a copy that is already queued or running is returned instead of a second one.
func (s *Service) Submit(r Request) (Job, error) {
	if r.Kind != KindPrepare {
		return s.Store.add(r, nil)
	}
	return s.Store.add(r, func(j Job) bool {
		return j.Request.Kind == KindPrepare && j.Request.Folder == r.Folder && (j.Request.Write || !r.Write)
	})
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
	job, err := s.Submit(Request{Kind: KindPrepare, Work: work, Folder: folder})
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
	jobs, err := s.Store.List()
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if job.Request.Work != work || job.State.Status.Terminal() {
			continue
		}
		if _, err := s.Store.Update(job.Request.ID, func(st *State) bool {
			if st.Status.Terminal() {
				return false
			}
			st.Stop = true
			return true
		}); err != nil {
			return err
		}
		job, err := s.Await(ctx, job.Request.ID, stopWait)
		if err != nil {
			return err
		}
		if !job.State.Status.Terminal() && job.State.Status != StatusQueued {
			return errStillRuns
		}
	}
	return nil
}
