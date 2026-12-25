package meetings

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Runner is the process of one job: it holds the lock of the job, drives the engine, keeps what the engine observes and obeys
// the commands. It ends when the job ends, when it is told to leave, and when its core is gone.
type Runner struct {
	Store  *Store
	Engine Engine
	// Parent is the control channel from the core: it ends when the core stops or dies.
	Parent io.Reader
	// Abandon is called when the engine does not stop in time: the process kills its group.
	Abandon func()
	// Poll is how often commands are looked for, Heartbeat how often the state is touched, TimeLimit how long a meeting may
	// last, LeaveWait how long leaving may take and StopWait how long a cancelled engine may take to return.
	Poll, Heartbeat, TimeLimit, LeaveWait, StopWait time.Duration
}

const (
	runnerPoll      = 500 * time.Millisecond
	runnerHeartbeat = 5 * time.Second
	// MeetingTimeLimit is how long the bot stays in one meeting.
	MeetingTimeLimit = 4 * time.Hour
	leaveWait        = 6 * time.Minute // the rest of the sound is recognised after leaving
	stopWait         = 5 * time.Second

	gapText = "компьютер не слушал: работа ядра прерывалась"
)

func positive(d, fallback time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return fallback
}

// Run runs the job to its end.
func (r *Runner) Run(ctx context.Context, id int) error {
	release, free, err := r.Store.TryRunLock(id)
	if err != nil {
		return err
	}
	if !free {
		return fmt.Errorf("meetings: job %d already runs", id)
	}
	defer release()
	job, err := r.Store.Load(id)
	if err != nil || job.State.Status.Terminal() {
		return err
	}
	commands, err := r.Store.Commands(id)
	if err != nil {
		return err
	}
	if op := commanded(commands); op != "" {
		job, err = r.Store.Update(id, func(st *State) bool { stopped(st, op); return true })
		_ = r.Store.cleanUp(job) // the supervisor retries
		return err
	}
	s := &sink{store: r.Store, job: job, count: job.State.Utterances}
	meeting := job.Request.Kind == KindMeeting
	var origin time.Time // of an earlier run of the meeting that got in
	if meeting && job.State.Attempts > 1 && !job.State.JoinedAt.IsZero() {
		origin = job.State.JoinedAt
		if err := s.gap(); err != nil {
			return err
		}
	}
	dir := r.Store.JobDir(id)
	if err := os.MkdirAll(filepath.Join(dir, audioDir), 0o700); err != nil {
		return fmt.Errorf("meetings: prepare a job: %w", err)
	}

	lost := make(chan struct{})
	if r.Parent != nil {
		go func() {
			_, _ = io.Copy(io.Discard, r.Parent)
			close(lost)
		}()
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	controls := make(chan Control, 1)
	done := make(chan error, 1)
	if !meeting {
		if err := s.status(StatusTranscribing); err != nil {
			return err
		}
	}
	go func() {
		if meeting {
			done <- r.Engine.Meeting(runCtx, MeetingRequest{
				JobID: id, Platform: job.Request.Platform, Link: job.Request.Link, BotName: job.Request.BotName,
				AudioDir: filepath.Join(dir, audioDir), Origin: origin,
			}, controls, s)
			return
		}
		done <- r.Engine.Transcribe(runCtx, FileRequest{JobID: id, Path: filepath.Join(dir, job.Request.Input), AudioDir: filepath.Join(dir, audioDir)}, s)
	}()

	poll := time.NewTicker(positive(r.Poll, runnerPoll))
	defer poll.Stop()
	heartbeat := time.NewTicker(positive(r.Heartbeat, runnerHeartbeat))
	defer heartbeat.Stop()
	began := r.Store.now()
	if !job.State.JoinedAt.IsZero() {
		began = job.State.JoinedAt
	}
	leaving := "" // why the meeting is being left
	var leaveBy <-chan time.Time
	leave := func(why string) {
		if leaving == "" {
			if meeting {
				controls <- ControlLeave
				leaveBy = time.After(positive(r.LeaveWait, leaveWait))
			} else {
				cancel()
				leaveBy = time.After(positive(r.StopWait, stopWait))
			}
		}
		leaving = why
	}
	// abandon cancels the engine and, when it does not return in time, records the outcome and kills the process group.
	abandon := func(record func()) {
		cancel()
		select {
		case err = <-done:
			record()
		case <-time.After(positive(r.StopWait, stopWait)):
			err = errors.New("meetings: the engine did not stop in time")
			record()
			if r.Abandon != nil {
				r.Abandon()
			}
		}
	}
	// asked takes a command that came after the last poll: a meeting somebody stopped is over, not interrupted.
	asked := func() {
		if commands, err := r.Store.Commands(id); err == nil && leaving == "" {
			leaving = commanded(commands)
		}
	}
	interrupted := func() {
		_, _ = r.Store.Update(id, func(st *State) bool {
			st.Status, st.UpdatedAt = StatusInterrupted, r.Store.now()
			return true
		})
	}
	for {
		select {
		case err = <-done:
			select {
			case <-lost:
				asked()
				if leaving == "" && !s.over() {
					interrupted()
					return nil
				}
			default:
			}
			return r.finish(job, s, leaving, err)
		case <-lost:
		case <-ctx.Done():
		case <-leaveBy:
			var finished error
			abandon(func() { finished = r.finish(job, s, leaving, err) })
			return finished
		case <-heartbeat.C:
			_, _ = r.Store.Update(id, func(st *State) bool { st.UpdatedAt = r.Store.now(); return true })
			continue
		case <-poll.C:
			commands, cerr := r.Store.Commands(id)
			if cerr == nil {
				if op := commanded(commands); op != "" {
					leave(op)
				}
			}
			if meeting && r.Store.now().Sub(began) >= positive(r.TimeLimit, MeetingTimeLimit) {
				leave(ReasonTimeLimit)
			}
			continue
		}
		// The core is gone: what was recorded stays, and a later core may return to the meeting.
		var finished error
		abandon(func() {
			asked()
			if leaving != "" || s.over() {
				finished = r.finish(job, s, leaving, err)
				return
			}
			interrupted()
		})
		return finished
	}
}

// finish records how the job ended and drops its sound.
func (r *Runner) finish(job Job, s *sink, leaving string, failure error) error {
	ended, refused := s.outcome()
	meeting := job.Request.Kind == KindMeeting
	final, err := r.Store.Update(job.Request.ID, func(st *State) bool {
		switch {
		case refused != "":
			st.Status, st.Reason = StatusRefused, refused
		case ended == "" && (leaving == CommandLeave || leaving == CommandStop):
			stopped(st, leaving)
		case ended != "":
			st.Status, st.Reason = StatusDone, ended
		case leaving != "":
			st.Status, st.Reason = StatusDone, leaving
		case errors.Is(failure, ErrEngineUnavailable):
			st.Status, st.Reason = StatusRefused, ReasonEngineUnavailable
		case errors.Is(failure, ErrToolsMissing):
			st.Status, st.Reason = StatusRefused, ReasonToolsMissing
		case failure != nil:
			st.Status, st.Reason, st.Detail = StatusFailed, ReasonEngineFailed, detail(failure, job.Request.Link)
		default:
			st.Status, st.Reason = StatusDone, ""
			if meeting {
				st.Reason = ReasonEnded
			}
		}
		st.UpdatedAt = r.Store.now()
		return true
	})
	if err == nil {
		_ = r.Store.cleanUp(final) // the supervisor retries
	}
	return err
}

// detail is a failure in one bounded line, without the password of the link.
func detail(err error, link string) string {
	text := err.Error()
	if link != "" {
		text = strings.ReplaceAll(text, link, SafeLink(link))
	}
	return cut(clean(text), maxDetailBytes)
}

// sink keeps what the engine observes.
type sink struct {
	store *Store
	job   Job

	mu             sync.Mutex
	count          int
	ended, refused string
}

var _ Sink = (*sink)(nil)

func (s *sink) over() bool {
	ended, refused := s.outcome()
	return ended != "" || refused != ""
}

func (s *sink) outcome() (ended, refused string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ended, s.refused
}

func (s *sink) update(change func(*State)) error {
	_, err := s.store.Update(s.job.Request.ID, func(st *State) bool {
		change(st)
		st.UpdatedAt = s.store.now()
		return true
	})
	return err
}

func (s *sink) status(v Status) error {
	return s.update(func(st *State) { st.Status = v })
}

// gap marks the time between the interruption of a meeting and the return to it.
func (s *sink) gap() error {
	kept, err := s.store.Transcript(s.job.Request.ID)
	if err != nil {
		return err
	}
	last := 0.0
	if len(kept) > 0 {
		last = kept[len(kept)-1].End
	}
	end := max(last, s.store.now().Sub(s.job.State.JoinedAt).Seconds())
	return s.store.AppendUtterance(s.job.Request.ID, Utterance{Start: last, End: end, Text: gapText, Gap: true})
}

// Trouble implements [Sink].
func (s *sink) Trouble(code string) error {
	if code = cut(clean(code), 64); code == "" {
		return nil
	}
	return s.update(func(st *State) {
		if !slices.Contains(st.Troubles, code) && len(st.Troubles) < 8 {
			st.Troubles = append(slices.Clip(st.Troubles), code)
		}
	})
}

// Phase implements [Sink].
func (s *sink) Phase(p Phase, reason string) error {
	reason = cut(clean(reason), 64)
	switch p {
	case PhaseJoining:
		return s.status(StatusJoining)
	case PhaseWaitingRoom:
		return s.status(StatusWaitingRoom)
	case PhaseInMeeting:
		return s.update(func(st *State) {
			st.Status = StatusInMeeting
			if st.JoinedAt.IsZero() {
				st.JoinedAt = s.store.now()
			}
		})
	case PhaseEnded, PhaseRefused:
		s.mu.Lock()
		defer s.mu.Unlock()
		if p == PhaseEnded {
			s.ended = reason
			if reason == "" {
				s.ended = ReasonEnded
			}
			return nil
		}
		s.refused = reason
		if reason == "" {
			s.refused = ReasonEngineFailed
		}
		return nil
	}
	return fmt.Errorf("meetings: unknown phase %q", p)
}

// Participants implements [Sink].
func (s *sink) Participants(names []string) error {
	var kept []string
	for _, name := range names {
		if name = CleanName(name); name != "" && len(kept) < maxParticipants && !slices.Contains(kept, name) {
			kept = append(kept, name)
		}
	}
	return s.update(func(st *State) { st.Participants = kept })
}

// Utterance implements [Sink]. A participant's stop is kept the moment it is read: the engine ends the meeting only after the
// rest of the sound is recognised, and a process that dies before that must not return to it.
func (s *sink) Utterance(u Utterance) error {
	if u.Chat && stopAsked(u.Text) {
		if err := s.store.Command(s.job.Request.ID, CommandStop); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	at := func(v float64) float64 {
		if math.IsNaN(v) || v < 0 || v > 1e7 {
			return 0
		}
		return v
	}
	u.Start, u.End, u.Speaker = at(u.Start), at(u.End), CleanName(u.Speaker)
	if u.Chat { // a message of the chat carries no time of its own
		job, err := s.store.Load(s.job.Request.ID)
		if err != nil {
			return err
		}
		u.Start, u.End = 0, 0
		if !job.State.JoinedAt.IsZero() {
			u.Start = max(0, s.store.now().Sub(job.State.JoinedAt).Seconds())
		}
	}
	u.End = max(u.Start, u.End)
	for _, text := range split(clean(cut(u.Text, maxSpeechBytes))) {
		u.Text = text
		if err := s.store.AppendUtterance(s.job.Request.ID, u); err != nil {
			return err
		}
		s.count++
	}
	return s.update(func(st *State) { st.Utterances = s.count })
}
