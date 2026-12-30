package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/speechv1"
)

type speechStand struct {
	voice    func(context.Context, []byte, string, float64, func(float64)) (VoiceText, error)
	renewals []speechv1.PollBody
	ready    bool
	jobs     []speechv1.PollResponse
	stop     bool
	states   []string
	answers  []speechv1.AnswerBody
	refusals int
	hear     func(context.Context) (string, error)
}

func (s *speechStand) PollSpeech(ctx context.Context, body speechv1.PollBody) (speechv1.PollResponse, error) {
	if body.Working != nil {
		s.renewals = append(s.renewals, body)
	}
	if body.Working != nil && s.stop {
		return speechv1.PollResponse{Stop: true}, nil
	}
	if body.Working == nil {
		s.states = append(s.states, body.State)
		if len(s.jobs) > 0 {
			out := s.jobs[0]
			s.jobs = s.jobs[1:]
			return out, nil
		}
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Duration(body.WaitMs) * time.Millisecond):
	}
	return speechv1.PollResponse{}, ctx.Err()
}

func (s *speechStand) SpeechRecording(context.Context, speechv1.Lease) ([]byte, error) {
	return []byte("sound"), nil
}

func (s *speechStand) AnswerSpeech(_ context.Context, body speechv1.AnswerBody) error {
	if s.refusals > 0 {
		s.refusals--
		return errors.New("the way is broken")
	}
	s.answers = append(s.answers, body)
	return nil
}

func (s *speechStand) Ready() bool { return s.ready }

func (s *speechStand) Prepare(context.Context) error {
	time.Sleep(time.Minute)
	s.ready = true
	return nil
}

func (s *speechStand) Recognize(ctx context.Context, _ []byte, _ string) (string, error) {
	return s.hear(ctx)
}

func (s *speechStand) Voice(ctx context.Context, data []byte, language string, seconds float64, progress func(float64)) (VoiceText, error) {
	return s.voice(ctx, data, language, seconds, progress)
}

func runSpeech(t *testing.T, s *speechStand, eager bool) {
	t.Helper()
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Minute)
	defer stop()
	NewSpeech(s, s, eager, slog.New(slog.DiscardHandler)).Run(ctx)
}

func TestSpeechAnswersEveryTakenRecording(t *testing.T) {
	job := speechv1.PollResponse{Recording: &speechv1.Lease{ID: "a", LeaseID: "1"}}
	for name, c := range map[string]struct {
		text    string
		err     error
		failure string
	}{
		"text":         {text: "привет"},
		"silence":      {},
		"broken sound": {err: ErrSpeechRecording, failure: speechv1.FailureRecording},
		"broken tools": {err: errors.New("exit status 1"), failure: speechv1.FailureTools},
	} {
		synctest.Test(t, func(t *testing.T) {
			s := &speechStand{ready: true, jobs: []speechv1.PollResponse{job}, refusals: 1, hear: func(context.Context) (string, error) { return c.text, c.err }}
			runSpeech(t, s, false)
			if len(s.answers) != 1 || s.answers[0].Lease != *job.Recording || s.answers[0].Text != c.text || s.answers[0].Failure != c.failure {
				t.Errorf("%s: %+v", name, s.answers)
			}
		})
	}
	// A cancelled recording is dropped at once and nothing is said about it.
	synctest.Test(t, func(t *testing.T) {
		s := &speechStand{ready: true, stop: true, jobs: []speechv1.PollResponse{job}, hear: func(ctx context.Context) (string, error) { <-ctx.Done(); return "", ctx.Err() }}
		runSpeech(t, s, false)
		if len(s.answers) != 0 {
			t.Errorf("cancelled: %+v", s.answers)
		}
	})
}

func TestSpeechIsInstalledWhenItIsNeeded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &speechStand{}
		runSpeech(t, s, false)
		if s.ready || s.states[0] != speechv1.StateMissing {
			t.Errorf("installed without a dictation: %v", s.states)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		s := &speechStand{jobs: []speechv1.PollResponse{{Prepare: true}}}
		runSpeech(t, s, false)
		if !s.ready || s.states[1] != speechv1.StatePreparing || s.states[len(s.states)-1] != speechv1.StateReady {
			t.Errorf("%v", s.states)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		s := &speechStand{}
		runSpeech(t, s, true)
		if !s.ready {
			t.Error("a server did not install it at its start")
		}
	})
}

type managedSpeechStand struct {
	speechStand
	next      int
	readyJobs chan struct{}
	completed chan struct{}
	release   chan struct{}
}

func (m *managedSpeechStand) PollSpeech(ctx context.Context, b speechv1.PollBody) (speechv1.PollResponse, error) {
	if b.Working != nil {
		return speechv1.PollResponse{}, nil
	}
	if m.next == 4 {
		<-ctx.Done()
		return speechv1.PollResponse{}, ctx.Err()
	}
	m.next++
	return speechv1.PollResponse{Recording: &speechv1.Lease{ID: strconv.Itoa(m.next), LeaseID: "lease"}}, nil
}

func (m *managedSpeechStand) Recognize(ctx context.Context, _ []byte, _ string) (string, error) {
	m.readyJobs <- struct{}{}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-m.release:
		return "heard", nil
	}
}

func (m *managedSpeechStand) AnswerSpeech(_ context.Context, _ speechv1.AnswerBody) error {
	m.completed <- struct{}{}
	return nil
}

func TestManagedSpeechBoundsLeases(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &managedSpeechStand{readyJobs: make(chan struct{}, 4), completed: make(chan struct{}, 4), release: make(chan struct{})}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		m.ready = true
		go NewSpeech(m, m, true, slog.Default()).RunManaged(ctx)
		synctest.Wait()
		if len(m.readyJobs) != 3 || m.next != 3 {
			t.Fatalf("started=%d taken=%d", len(m.readyJobs), m.next)
		}
		close(m.release)
		synctest.Wait()
		if len(m.completed) != 4 {
			t.Fatal("incomplete", len(m.completed))
		}
	})
}
