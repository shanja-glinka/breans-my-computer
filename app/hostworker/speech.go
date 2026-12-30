package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/speechv1"
)

// ErrSpeechGone reports a recording this computer does not hold any more.
var ErrSpeechGone = errors.New("the dictated recording is not held any more")

// ErrSpeechRecording reports a recording that is not readable speech.
var ErrSpeechRecording = errors.New("the dictated recording is not readable speech")

// SpeechLink is Orchestrator's side of dictation and voice messages (D-225, D-270).
type SpeechLink interface {
	// PollSpeech is held until there is something to do.
	PollSpeech(ctx context.Context, body speechv1.PollBody) (speechv1.PollResponse, error)
	// SpeechRecording reads a taken recording, or [ErrSpeechGone].
	SpeechRecording(ctx context.Context, lease speechv1.Lease) ([]byte, error)
	AnswerSpeech(ctx context.Context, body speechv1.AnswerBody) error
}

// VoiceText is the result of a local voice job. It carries no authority to publish.
type VoiceText struct {
	Text, Language, Model string
	ProcessedMs           int
}

// VoiceRecognizer recognises voice messages and reports processed audio seconds.
type VoiceRecognizer interface {
	Voice(ctx context.Context, data []byte, language string, seconds float64, progress func(float64)) (VoiceText, error)
}

// SpeechRecognizer turns speech into text on this computer.
type SpeechRecognizer interface {
	VoiceRecognizer
	// Ready reports whether the recogniser is installed.
	Ready() bool
	// Prepare verifies and restores the local program.
	Prepare(ctx context.Context) error
	// Recognize returns the text of a recording, "" for silence, or [ErrSpeechRecording].
	Recognize(ctx context.Context, recording []byte, language string) (string, error)
}

const (
	speechRetry = 5 * time.Second
	// speechAgain is how long a failed installation waits before it is tried again.
	speechAgain = 10 * time.Minute
	// speechBeat is how often the computer says that it still works on a recording.
	speechBeat = 1500 * time.Millisecond
	// speechLimit bounds the recognition of one recording: five minutes of sound on a slow computer.
	speechLimit = 5 * time.Minute
)

// Speech recognises the dictated recordings of this computer's owner, or of everyone on a server (D-225). Local recognition takes one at a time. The
// recording is in memory and in a private directory only while it is recognised, and neither it nor its text is logged.
type Speech struct {
	servesVoice atomic.Bool
	link        SpeechLink
	asr         SpeechRecognizer
	// eager checks the executable at startup without running a recogniser.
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

// ServesVoice is Core's last answer, independent of local model readiness.
func (s *Speech) ServesVoice() bool { return s != nil && s.servesVoice.Load() }

// Run serves dictations and voice messages in the order Core assigns them.
func (s *Speech) Run(ctx context.Context) {
	s.run(ctx, 1)
}

// RunManaged keeps polling while the private service processes previous
// recordings. Bound the leases and audio buffers held on this host.
func (s *Speech) RunManaged(ctx context.Context) {
	const managedSlots = 3
	s.run(ctx, managedSlots)
}

func (s *Speech) run(ctx context.Context, limit int) {
	var running sync.WaitGroup
	defer running.Wait()
	slots := make(chan struct{}, limit)
	defer func() {
		if s.preparing != nil {
			<-s.preparing //nolint:errcheck // Shutdown only waits for the canceled installer to finish.
		}
	}()
	for ctx.Err() == nil {
		// One poller owns preparation and claims only when capacity is available.
		select {
		case <-ctx.Done():
			return
		case slots <- struct{}{}:
		}
		state := s.state(ctx)
		wait := speechv1.MaxWaitMs
		if state == speechv1.StatePreparing || state == speechv1.StateUnable {
			wait = 5000 // its own state changes meanwhile
		}
		out, err := s.link.PollSpeech(ctx, speechv1.PollBody{State: state, WaitMs: wait, Voice: true})
		if err == nil {
			s.servesVoice.Store(out.Voice)
		}
		switch {
		case err != nil:
			select {
			case <-ctx.Done():
			case <-time.After(s.retry):
			}
		case out.Prepare:
			s.prepare(ctx)
		case out.Recording != nil && (out.Recording.Kind == "" || out.Recording.Kind == speechv1.KindVoice):
			if limit == 1 {
				_, _ = s.recognize(ctx, *out.Recording, out.Language, float64(out.MaxSeconds), nil)
				break
			}
			running.Go(func() {
				defer func() { <-slots }()
				_, _ = s.recognize(ctx, *out.Recording, out.Language, float64(out.MaxSeconds), nil)
			})
			continue
		}
		<-slots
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

// keep uses a local clock: Core can return a voice renewal immediately. It never waits
// on the recogniser or its startup lock. A listen grant is only a right to fetch.
func (s *Speech) keep(ctx context.Context, lease speechv1.Lease, progress *atomic.Uint64, cancel context.CancelCauseFunc) {
	tick := time.NewTicker(s.beat)
	defer tick.Stop()
	for ctx.Err() == nil {
		out, err := s.link.PollSpeech(ctx, speechv1.PollBody{
			State: speechv1.StateReady, Voice: true, Working: &lease, Progress: math.Float64frombits(progress.Load()),
		})
		if out.Stop || errors.Is(err, ErrSpeechGone) {
			cancel(ErrSpeechGone)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// recognize owns the lease through fetch, startup, inference, access check and delivery.
func (s *Speech) recognize(parent context.Context, lease speechv1.Lease, language string, seconds float64, recheck func(context.Context) error) (speechv1.AnswerBody, error) {
	deadline, done := context.WithTimeout(parent, speechLimit)
	defer done()
	ctx, cancel := context.WithCancelCause(deadline)
	var progress atomic.Uint64
	if lease.Kind != speechv1.KindListen {
		kept := make(chan struct{})
		go func() {
			defer close(kept)
			s.keep(ctx, lease, &progress, cancel)
		}()
		defer func() { cancel(nil); <-kept }()
	} else {
		defer cancel(nil)
	}
	body := speechv1.AnswerBody{Lease: lease}
	started := time.Now()
	sound, err := s.link.SpeechRecording(ctx, lease)
	if err == nil && lease.Kind == "" {
		body.Text, err = s.asr.Recognize(ctx, sound, language)
	} else if err == nil {
		// Shared voice leases carry a canonical 16 kHz mono PCM16 prefix.
		length := min(seconds, float64(len(sound)-44)/32000)
		var result VoiceText
		result, err = s.asr.Voice(ctx, sound, language, seconds, func(processed float64) {
			if length > 0 && processed > 0 {
				progress.Store(math.Float64bits(min(1, processed/length)))
			}
		})
		if len(result.Text) > speechv1.MaxVoiceTextBytes || len(result.Model) > 128 || len(result.Language) > 16 {
			err = errors.New("speech result exceeds the protocol limit")
		}
		if err == nil {
			body.Text, body.Language, body.Model, body.ProcessedMs = result.Text, result.Language, result.Model, result.ProcessedMs
		}
	}
	if errors.Is(context.Cause(ctx), ErrSpeechGone) || errors.Is(err, ErrSpeechGone) {
		return speechv1.AnswerBody{}, ErrSpeechGone
	}
	switch {
	case errors.Is(err, ErrSpeechRecording):
		body.Failure = speechv1.FailureRecording
	case err != nil:
		body.Failure = speechv1.FailureTools
	}
	s.log.InfoContext(ctx, "speech recognition", slog.Int("bytes", len(sound)), slog.Duration("took", time.Since(started)), slog.String("failure", body.Failure))
	if lease.Kind == speechv1.KindListen {
		return body, ctx.Err()
	}
	answerCtx := ctx
	if lease.Kind == speechv1.KindVoice {
		if recheck != nil && ctx.Err() == nil {
			err = recheck(ctx)
			if err != nil {
				s.release(ctx, lease)
				return speechv1.AnswerBody{}, err
			}
		}
		if ctx.Err() != nil {
			s.release(ctx, lease)
			return speechv1.AnswerBody{}, ctx.Err()
		}
	} else {
		// A dictation must still report a recognition timeout to its waiting caller.
		answerCtx = parent
	}
	err = s.answer(answerCtx, body)
	if err != nil && lease.Kind == speechv1.KindVoice && parent.Err() != nil {
		s.release(ctx, lease)
	}
	return body, err
}

func (s *Speech) release(ctx context.Context, lease speechv1.Lease) {
	clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = s.link.AnswerSpeech(clean, speechv1.AnswerBody{Lease: lease, Failure: speechv1.FailureReleased})
}

// answer retries a transient delivery failure while the recording is held.
func (s *Speech) answer(ctx context.Context, body speechv1.AnswerBody) error {
	var err error
	for attempt := range 3 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(s.retry):
			}
		}
		send, done := context.WithTimeout(ctx, 15*time.Second)
		err = s.link.AnswerSpeech(send, body)
		done()
		if err == nil || errors.Is(err, ErrSpeechGone) {
			break
		}
	}
	return err
}
