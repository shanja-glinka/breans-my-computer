package hostworker

import (
	"context"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/speechv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/toolv1"
)

// UseSpeech attaches the worker's shared recogniser before the first turn.
func (l *AssistantLoops) UseSpeech(s *Speech) { l.speech = s }

const voiceCallLimit = 25 * time.Second

type voiceRead func(context.Context, bool) (toolv1.Result, error)

type voiceSource struct {
	message, media string
	revision       int64
}

// A turn holds only unfinished deliveries. A long listen has one local recipient,
// even when the first MCP call has already returned. Never replay a delivered answer.
type voiceJobs struct {
	mu         sync.Mutex
	generation uint64
	pending    map[voiceSource]*voiceJob
}

type voiceJob struct {
	cancel context.CancelFunc
	done   chan struct{}
	result toolv1.Result
	err    error
}

func (v *voiceJobs) stop() {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, j := range v.pending {
		j.cancel()
	}
	v.pending = nil
	v.generation++
}

func (v *voiceJobs) take(key voiceSource, j *voiceJob) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.pending[key] != j {
		return false
	}
	delete(v.pending, key)
	j.cancel()
	return true
}

// transcribe is shared by dynamic tools, Discussion and pinned session reads.
// Only a granted job may outlive this call. Its parent is the turn.
func (v *voiceJobs) transcribe(ctx, turn context.Context, s *Speech, key voiceSource, read voiceRead) (toolv1.Result, error) {
	call, cancel := context.WithTimeout(ctx, voiceCallLimit)
	defer cancel()
	v.mu.Lock()
	generation := v.generation
	v.mu.Unlock()
	for {
		if ctx.Err() != nil {
			return toolv1.Result{}, ctx.Err()
		}
		if call.Err() != nil {
			return voiceReason("working", ""), nil
		}
		v.mu.Lock()
		job := v.pending[key]
		stopped := generation != v.generation
		v.mu.Unlock()
		if stopped || turn.Err() != nil {
			return toolv1.Result{}, context.Canceled
		}
		if job == nil {
			out, err := read(call, false)
			if err != nil && call.Err() != nil && ctx.Err() == nil {
				return voiceReason("working", ""), nil
			}
			if err != nil {
				return toolv1.Result{}, err
			}
			info := out.Voice
			if info == nil {
				return toolv1.Result{}, producttools.ErrDenied
			}
			switch info.State {
			case "ready":
				if info.Grant != nil || len(out.Data) == 0 || len(out.Data) > speechv1.MaxVoiceTextBytes {
					return toolv1.Result{}, producttools.ErrDenied
				}
				return out, nil
			case "working":
				sleep(call, speechBeat)
				continue
			case "none", "failed":
				return voiceReason(info.State, info.Reason), nil
			case "granted":
				g := info.Grant
				if g == nil || g.ID != key.media || g.LeaseID == "" || (g.Kind != speechv1.KindVoice && g.Kind != speechv1.KindListen) {
					return toolv1.Result{}, producttools.ErrDenied
				}
				if s == nil || !s.asr.Ready() || info.LimitMs <= 0 {
					if s != nil && g.Kind == speechv1.KindVoice {
						s.release(ctx, *g)
					}
					return voiceReason("failed", "no_recognizer"), nil
				}
				job = v.start(turn, generation, s, key, *info, read)
				if job == nil {
					if g.Kind == speechv1.KindVoice {
						s.release(ctx, *g)
					}
					return toolv1.Result{}, context.Canceled
				}
			default:
				return toolv1.Result{}, producttools.ErrDenied
			}
		}
		select {
		case <-job.done:
			if !v.take(key, job) {
				return toolv1.Result{}, producttools.ErrDenied
			}
			if job.err != nil {
				return toolv1.Result{}, job.err
			}
			if job.result.Voice == nil {
				continue
			} // Read the committed text from Core.
			if job.result.Voice.State == "ready" {
				if _, err := read(call, true); err != nil {
					return toolv1.Result{}, err
				}
			}
			return job.result, nil
		case <-call.Done():
			if ctx.Err() != nil {
				v.take(key, job)
				return toolv1.Result{}, ctx.Err()
			}
			return voiceReason("working", ""), nil
		}
	}
}

func (v *voiceJobs) start(turn context.Context, generation uint64, s *Speech, key voiceSource, info toolv1.VoiceRead, read voiceRead) *voiceJob {
	v.mu.Lock()
	defer v.mu.Unlock()
	// The turn can end while the grant is in flight.
	if generation != v.generation || turn.Err() != nil {
		return nil
	}
	if j := v.pending[key]; j != nil {
		return j
	}
	if v.pending == nil {
		v.pending = make(map[voiceSource]*voiceJob)
	}
	ctx, cancel := context.WithCancel(turn)
	j := &voiceJob{cancel: cancel, done: make(chan struct{})}
	v.pending[key] = j
	go func() {
		defer close(j.done)
		g := *info.Grant
		body, err := s.recognize(ctx, g, info.Language, float64(info.LimitMs)/1000, func(ctx context.Context) error {
			_, err := read(ctx, true)
			return err
		})
		switch {
		case err != nil:
			j.err = err
		case body.Failure == speechv1.FailureTools:
			j.result = voiceReason("failed", "recognition_failed")
		case g.Kind == speechv1.KindVoice: // The next read observes the authoritative result.
		case body.Failure == speechv1.FailureRecording:
			j.result = voiceReason("failed", "unreadable")
		case body.Text == "":
			j.result = voiceReason("failed", "no_speech")
		default:
			info.State, info.Grant, info.ProcessedMs, info.Language = "ready", nil, body.ProcessedMs, body.Language
			j.result = toolv1.Result{Voice: &info, Data: []byte(body.Text), MIME: "text/plain", Representation: "content", Status: "full"}
			if info.DurationMs > info.LimitMs {
				j.result.Status = "partial"
			}
		}
	}()
	return j
}

func voiceReason(state, code string) toolv1.Result {
	var reason string
	switch code {
	case "not_addressed":
		reason = "This recording was not addressed to you. Ask the sender to address it to you or request its text."
	case "no_recognizer":
		reason = "Speech recognition is unavailable on this computer. Try again when it is ready or ask the sender for text."
	case "no_speech":
		reason = "No speech was detected. Ask the sender for a clearer recording or text."
	case "unreadable":
		reason = "The recording could not be decoded. Ask for a WAV file or text."
	case "too_large":
		reason = "The audio file exceeds the download limit. Ask for a shorter clip or text."
	default:
		reason = "Recognition failed. Try again or ask the sender for text."
	}
	if state == "working" {
		reason = "Recognition is still running. Call transcribe_audio again for this recording."
	}
	return toolv1.Result{Voice: &toolv1.VoiceRead{State: state, Reason: code}, Reason: reason, Status: "not_read"}
}
