package meetings

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/meetingv1"
)

// Caller is who a command comes from: the scope its tool call was confirmed for and the links the owner wrote there, the
// newest first.
type Caller struct {
	Scope string
	Links []meetingv1.Link
}

// Service is what the commands of the agent do with the jobs. It never runs a job itself: the supervisor of the work core
// confirms and runs them.
type Service struct {
	Store *Store
	Parse LinkParser
	// AckTimeout is how long a new job waits for the confirmation of the work core; Poll is how often it is looked for.
	AckTimeout, Poll time.Duration
}

// The reasons a command is refused before a job exists or runs.
const (
	ReasonNoScope      = "no_scope"
	ReasonNotOwnerLink = "not_owner_link"
	ReasonLinkBusy     = "link_busy"
	ReasonQueueFull    = "queue_full"
	ReasonTooLarge     = "too_large"
	// ReasonHalted refuses a return to a meeting the bot was stopped on without a newer message of the owner, and
	// ReasonLeaving a join while the stopped bot is still on its way out.
	ReasonHalted  = "halted"
	ReasonLeaving = "leaving"
)

// Refusal is a command the rules do not allow; Reason is one of the Reason constants.
type Refusal struct{ Reason string }

func (r *Refusal) Error() string { return "meetings: refused: " + r.Reason }

const (
	ackTimeout = 10 * time.Second
	ackPoll    = 100 * time.Millisecond

	// DefaultBotName is what the participants see when no name was given.
	DefaultBotName = "Ассистент · конспект"

	// MaxInputBytes bounds a recording given to transcribe.
	MaxInputBytes = 2 << 30
	maxFileJobs   = 10
)

func (s *Service) check(c Caller) error {
	if !meetingv1.ValidScope(c.Scope) {
		return &Refusal{ReasonNoScope}
	}
	return nil
}

// Join asks to attend the meeting of link, which the owner must have written in the caller's scope. A live job of the same
// room in the same scope is returned instead of a second one. A meeting the bot was stopped on is entered again only by a
// newer message of the owner: in the Work of the stopped job, one later than its basis. Another Work is an assignment of its own.
func (s *Service) Join(ctx context.Context, c Caller, link, botName string) (Job, error) {
	if err := s.check(c); err != nil {
		return Job{}, err
	}
	meeting, err := s.Parse(link)
	if err != nil {
		return Job{}, &Refusal{ReasonBadLink}
	}
	basis, ok := LinkBasis(s.Parse, meeting.Link, c.Links)
	if !ok {
		return Job{}, &Refusal{ReasonNotOwnerLink}
	}
	if meeting.Platform == "breans" {
		// Only a private tool call on this owner's computer has the second credential.
		// Match the link verbatim first. Never let a model specify the browser credential or destination.
		joined, allowed := computerAdmission(s.Parse, c.Scope, meeting, basis)
		if !allowed {
			return Job{}, &Refusal{ReasonNotOwnerLink}
		}
		meeting.Link = joined
	}
	if botName = CleanName(botName); botName == "" {
		botName = DefaultBotName
	}
	_, work := meetingv1.WorkOf(c.Scope)
	var job Job
	err = s.Store.Exclusive(func() error {
		jobs, err := s.Store.List()
		if err != nil {
			return err
		}
		var live *Job
		for i, have := range jobs {
			if have.Request.Kind != KindMeeting || have.Request.Room != meeting.Room {
				continue
			}
			commands, err := s.Store.Commands(have.Request.ID)
			if err != nil {
				return err
			}
			halted, over := haltedAt(have, commands), have.State.Status.Terminal()
			switch {
			case halted.IsZero():
				if !over {
					live = &jobs[i]
				}
			case !over:
				return &Refusal{ReasonLeaving}
			case work && have.Request.Scope == c.Scope && basis.Seq <= have.Request.BasisSeq,
				!work && (basis.Message == have.Request.BasisMessage || !basis.At.IsZero() && !basis.At.After(halted)):
				return &Refusal{ReasonHalted}
			}
		}
		if live != nil {
			if live.Request.Scope != c.Scope {
				return &Refusal{ReasonLinkBusy}
			}
			job = *live
			return nil
		}
		job, err = s.Store.Create(Request{
			Kind: KindMeeting, Scope: c.Scope, Platform: meeting.Platform, Link: meeting.Link, Room: meeting.Room,
			BasisMessage: basis.Message, BasisAt: basis.At, BasisSeq: basis.Seq, BotName: botName, AcceptBy: s.acceptBy(),
		}, nil)
		return err
	})
	if err != nil {
		return Job{}, err
	}
	return s.confirm(ctx, job)
}

// haltedAt is when the owner or a participant stopped the job; zero when nobody did.
func haltedAt(job Job, commands []Command) time.Time {
	var at time.Time
	for _, c := range commands {
		if (c.Op == CommandLeave || c.Op == CommandStop) && c.At.After(at) {
			at = c.At
		}
	}
	if at.IsZero() && (job.State.Reason == ReasonLeft || job.State.Reason == ReasonStopped) {
		at = job.State.EndedAt
	}
	return at
}

func (s *Service) acceptTimeout() time.Duration {
	if s.AckTimeout > 0 {
		return s.AckTimeout
	}
	return ackTimeout
}

func (s *Service) acceptBy() time.Time { return s.Store.now().Add(s.acceptTimeout()) }

// Transcribe queues the recording src, called name by the owner, with the extension ext.
func (s *Service) Transcribe(ctx context.Context, c Caller, name, ext string, src io.Reader) (Job, error) {
	if err := s.check(c); err != nil {
		return Job{}, err
	}
	staged, err := os.CreateTemp(s.Store.root, ".new-input-*")
	if err != nil {
		return Job{}, fmt.Errorf("meetings: copy the recording: %w", err)
	}
	defer func() { _ = os.Remove(staged.Name()) }() // gone after the rename
	n, err := io.Copy(staged, io.LimitReader(src, MaxInputBytes+1))
	if cerr := staged.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return Job{}, fmt.Errorf("meetings: copy the recording: %w", err)
	}
	if n > MaxInputBytes {
		return Job{}, &Refusal{ReasonTooLarge}
	}
	input := "input" + filepath.Base("x" + ext)[1:]
	var job Job
	err = s.Store.Exclusive(func() error {
		jobs, err := s.Store.List()
		if err != nil {
			return err
		}
		live := 0
		for _, have := range jobs {
			if have.Request.Kind == KindFile && !have.State.Status.Terminal() {
				live++
			}
		}
		if live >= maxFileJobs {
			return &Refusal{ReasonQueueFull}
		}
		job, err = s.Store.Create(Request{Kind: KindFile, Scope: c.Scope, Input: input, InputName: CleanName(name), AcceptBy: s.acceptBy()}, func(dir string) error {
			if err := os.Rename(staged.Name(), filepath.Join(dir, input)); err != nil {
				return fmt.Errorf("meetings: keep the recording: %w", err)
			}
			return nil
		})
		return err
	})
	if err != nil {
		return Job{}, err
	}
	return s.confirm(ctx, job)
}

// confirm waits for the work core to take a queued job. Without a confirmation, and when the job cannot be read, the job is
// withdrawn: nothing joins a meeting later than the owner expects it.
func (s *Service) confirm(ctx context.Context, job Job) (Job, error) {
	poll := s.Poll
	if poll <= 0 {
		poll = ackPoll
	}
	deadline := time.NewTimer(s.acceptTimeout())
	defer deadline.Stop()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	id := job.Request.ID
	// Under the lock of the state: the core either took the job before this or never does.
	withdraw := func() (Job, error) {
		return s.Store.Update(id, func(st *State) bool {
			if st.Status != StatusQueued {
				return false
			}
			st.Status, st.Reason = StatusCancelled, ReasonNoCore
			return true
		})
	}
	for job.State.Status == StatusQueued {
		var next Job
		var err error
		select {
		case <-ticker.C:
			if next, err = s.Store.Load(id); err != nil {
				_, werr := withdraw()
				return job, errors.Join(err, werr)
			}
		case <-deadline.C:
			next, err = withdraw()
		case <-ctx.Done():
			next, err = withdraw()
		}
		if err != nil {
			return job, err
		}
		job = next
	}
	if job.State.Status == StatusCancelled && job.State.Reason == ReasonNoCore {
		_ = s.Store.cleanUp(job) // the supervisor retries
	}
	return job, nil
}

// Get returns a job of the caller's scope; a job of another scope does not exist for the caller, whatever its state is.
func (s *Service) Get(c Caller, id int) (Job, error) {
	if err := s.check(c); err != nil {
		return Job{}, err
	}
	request, err := s.Store.request(id)
	if err != nil {
		return Job{}, err
	}
	if request.Scope != c.Scope {
		return Job{}, ErrNotFound
	}
	return s.Store.Load(id)
}

// List returns the jobs of the caller's scope, the newest first.
func (s *Service) List(c Caller) ([]Job, error) {
	if err := s.check(c); err != nil {
		return nil, err
	}
	jobs, err := s.Store.List()
	if err != nil {
		return nil, err
	}
	jobs = slices.DeleteFunc(jobs, func(j Job) bool { return j.Request.Scope != c.Scope })
	slices.Reverse(jobs)
	return jobs, nil
}

// Leave asks to leave the meeting of a job, or to stop a transcription, and keeps what was recorded.
func (s *Service) Leave(c Caller, id int) (Job, error) {
	job, err := s.Get(c, id)
	if err != nil || job.State.Status.Terminal() {
		return job, err
	}
	return s.stop(job, CommandLeave)
}

// stop records a command and ends a job no process holds.
func (s *Service) stop(job Job, op string) (Job, error) {
	id := job.Request.ID
	if err := s.Store.Command(id, op); err != nil {
		return job, err
	}
	release, free, err := s.Store.TryRunLock(id)
	if err != nil || !free {
		return job, err // the process of the job reads the command
	}
	defer release()
	return s.Store.Update(id, func(st *State) bool {
		stopped(st, op)
		return true
	})
}

// stopped ends a job by a command: done when something was recorded, cancelled when nothing was.
func stopped(st *State, op string) {
	st.Status = StatusCancelled
	if !st.JoinedAt.IsZero() || st.Utterances > 0 {
		st.Status = StatusDone
	}
	st.Reason = ReasonLeft
	if op == CommandStop {
		st.Reason = ReasonStopped
	}
}

// commanded returns the strongest command given to a job: a participant's stop, then a leave; empty when there is none.
func commanded(commands []Command) string {
	op := ""
	for _, c := range commands {
		switch c.Op {
		case CommandStop:
			op = CommandStop
		case CommandLeave:
			if op == "" {
				op = CommandLeave
			}
		}
	}
	return op
}
