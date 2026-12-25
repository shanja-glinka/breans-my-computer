package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/speechv1"
)

// ErrSpeechGone reports a recording this computer does not hold any more.
var ErrSpeechGone = errors.New("the dictated recording is not held any more")

// ErrSpeechRecording reports a recording that is not readable speech.
var ErrSpeechRecording = errors.New("the dictated recording is not readable speech")

// SpeechLink is Orchestrator's side of dictation (D-225).
type SpeechLink interface {
	// PollSpeech is held until there is something to do.
	PollSpeech(ctx context.Context, body speechv1.PollBody) (speechv1.PollResponse, error)
	// SpeechRecording reads a taken recording, or [ErrSpeechGone].
	SpeechRecording(ctx context.Context, lease speechv1.Lease) ([]byte, error)
	AnswerSpeech(ctx context.Context, body speechv1.AnswerBody) error
}

// SpeechRecognizer turns speech into text on this computer.
type SpeechRecognizer interface {
	// Ready reports whether the recogniser is installed.
	Ready() bool
	// Prepare installs it; it takes minutes the first time.
	Prepare(ctx context.Context) error
	// Recognize returns the text of a recording, "" for silence, or [ErrSpeechRecording].
	Recognize(ctx context.Context, recording []byte, language string) (string, error)
}

const (
	speechRetry = 5 * time.Second
	// speechAgain is how long a failed installation waits before it is tried again.
	speechAgain = 10 * time.Minute
	// speechBeat is how often the computer says that it still works on a recording.
	speechBeat = 10 * time.Second
	// speechLimit bounds the recognition of one recording: five minutes of sound on a slow computer.
	speechLimit = 5 * time.Minute
)

// Speech recognises the dictated recordings of this computer's owner, or of everyone on a server (D-225). It takes one at a time. The
// recording is in memory and in a private directory only while it is recognised, and neither it nor its text is logged.
type Speech struct {
	link SpeechLink
	asr  SpeechRecognizer
	// eager installs the recogniser at the start: a server is asked to do so by its configuration, a computer by its owner's first dictation.
	eager bool
	log   *slog.Logger
	retry time.Duration
	beat  time.Duration

	preparing chan error
	failedAt  time.Time
}

// NewSpeech builds the loop.
func NewSpeech(link SpeechLink, asr SpeechRecognizer, eager bool, log *slog.Logger) *Speech {
	return &Speech{link: link, asr: asr, eager: eager, log: log, retry: speechRetry, beat: speechBeat}
}

// Run serves dictation until ctx ends.
func (s *Speech) Run(ctx context.Context) {
	for ctx.Err() == nil {
		state := s.state(ctx)
		wait := speechv1.MaxWaitMs
		if state == speechv1.StatePreparing || state == speechv1.StateUnable {
			wait = 5000 // its own state changes meanwhile
		}
		out, err := s.link.PollSpeech(ctx, speechv1.PollBody{State: state, WaitMs: wait})
		switch {
		case err != nil:
			select {
			case <-ctx.Done():
			case <-time.After(s.retry):
			}
		case out.Prepare:
			s.prepare(ctx)
		case out.Recording != nil:
			s.recognize(ctx, *out.Recording, out.Language)
		}
	}
}

// state is what the next poll says of the recogniser. It is called by the loop alone.
func (s *Speech) state(ctx context.Context) string {
	if s.preparing != nil {
		select {
		case err := <-s.preparing:
			s.preparing, s.failedAt = nil, time.Time{}
			if err != nil && ctx.Err() == nil {
				s.failedAt = time.Now()
				s.log.WarnContext(ctx, "speech recognition was not installed", slog.String("error", err.Error()))
			}
		default:
			return speechv1.StatePreparing
		}
	}
	switch {
	case s.asr.Ready():
		return speechv1.StateReady
	case !s.failedAt.IsZero() && time.Since(s.failedAt) < speechAgain:
		return speechv1.StateUnable
	case s.eager:
		s.prepare(ctx)
		return speechv1.StatePreparing
	}
	return speechv1.StateMissing
}

func (s *Speech) prepare(ctx context.Context) {
	if s.preparing != nil {
		return
	}
	done := make(chan error, 1)
	s.preparing = done
	s.log.InfoContext(ctx, "installing speech recognition")
	go func() { done <- s.asr.Prepare(ctx) }()
}

// recognize works on one taken recording while the polls keep it; a recording that is not wanted any more is dropped at once.
func (s *Speech) recognize(ctx context.Context, lease speechv1.Lease, language string) {
	ctx, stop := context.WithTimeout(ctx, speechLimit)
	defer stop()
	kept := make(chan struct{})
	go func() {
		defer close(kept)
		for {
			out, err := s.link.PollSpeech(ctx, speechv1.PollBody{State: speechv1.StateReady, Working: &lease, WaitMs: int(s.beat.Milliseconds())})
			if out.Stop {
				stop()
			}
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				select {
				case <-ctx.Done():
					return
				case <-time.After(s.retry):
				}
			}
		}
	}()
	body := speechv1.AnswerBody{Lease: lease}
	started := time.Now()
	sound, err := s.link.SpeechRecording(ctx, lease)
	if err == nil {
		body.Text, err = s.asr.Recognize(ctx, sound, language)
	}
	wanted := !errors.Is(context.Cause(ctx), context.Canceled) && !errors.Is(err, ErrSpeechGone)
	stop()
	<-kept
	if !wanted {
		return
	}
	switch {
	case errors.Is(err, ErrSpeechRecording):
		body.Failure = speechv1.FailureRecording
	case err != nil:
		body.Failure = speechv1.FailureTools
	}
	// Only the size and the time are logged: the text and what a program printed about it are the person's.
	s.log.InfoContext(ctx, "dictated recording", slog.Int("bytes", len(sound)), slog.Duration("took", time.Since(started)), slog.String("failure", body.Failure))
	s.answer(context.WithoutCancel(ctx), body)
}

// answer delivers the answer, again when the way to Orchestrator is broken for a moment.
func (s *Speech) answer(ctx context.Context, body speechv1.AnswerBody) {
	for range 3 {
		attempt, done := context.WithTimeout(ctx, 15*time.Second)
		err := s.link.AnswerSpeech(attempt, body)
		done()
		if err == nil || errors.Is(err, ErrSpeechGone) {
			return
		}
		time.Sleep(s.retry)
	}
}
