package main

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shanja-glinka/breans-speech/client"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/speechengine"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

type speechTools struct {
	loop          *hostworker.Speech
	home, program string
	managed       string
	enrollmentErr error
	personal      bool
	verify        func(context.Context) (string, error)
	log           *slog.Logger
	ready         atomic.Bool
	mu            sync.Mutex
	settings      string
	configured    bool
}

// Prepare checks the release in the background. A missing download never holds up
// worker registration, updates or the Work core.
func (t *speechTools) Prepare(ctx context.Context) error {
	for ctx.Err() == nil {
		if err := t.prepare(ctx); err == nil {
			t.ready.Store(true)
			return nil
		} else if ctx.Err() == nil {
			t.log.WarnContext(ctx, "speech is preparing", slog.String("reason", speechengine.Problem(err).Error()))
		}
		select {
		case <-ctx.Done():
		case <-time.After(t.retryDelay()):
		}
	}
	return ctx.Err()
}

func (t *speechTools) retryDelay() time.Duration {
	if t.managed != "" {
		return 5 * time.Second
	}
	return time.Minute
}

func (t *speechTools) prepare(ctx context.Context) error {
	if t.enrollmentErr != nil {
		return t.enrollmentErr
	}
	if t.managed != "" {
		c, err := speechengine.Managed(ctx, t.managed)
		if err != nil {
			return err
		}
		c.Close()
		return nil
	}
	if _, err := t.verify(ctx); err != nil {
		return err
	}
	if err := os.MkdirAll(t.home, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(t.home)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return speechengine.Failure("home_unsafe")
	}
	// Drain a service left behind by an interrupted worker before changing host policy.
	if err := client.Stop(ctx, t.home); err != nil {
		return err
	}
	policy := "allow_downloads = true\n"
	if !t.personal {
		policy = "allowed_engines = [\"tinyasr\"]\nallow_downloads = false\nmemory_cap_mb = 500\n"
	}
	return writeSpeechConfig(t.home, "policy.toml", policy)
}

// Ready reports a verified local program or an available managed service.
func (t *speechTools) Ready() bool { return t.ready.Load() }

// Recognize implements [hostworker.SpeechRecognizer].
func (t *speechTools) Recognize(ctx context.Context, recording []byte, language string) (string, error) {
	c, err := t.connect(ctx)
	if err != nil {
		return "", speechengine.Problem(err)
	}
	defer c.Close()
	return recognizeDictation(ctx, speechengine.Recognizer{Client: c, ProgramHome: t.program}, recording, language)
}

func recognizeDictation(ctx context.Context, r speechengine.Recognizer, recording []byte, language string) (string, error) {
	text, err := r.Dictation(ctx, recording, language)
	if errors.Is(err, speechengine.Failure("audio_unreadable")) || errors.Is(err, speechengine.Failure("too_long")) {
		return "", errors.Join(hostworker.ErrSpeechRecording, err)
	}
	return text, err
}

// Voice uses the same verified instance and policy as dictation and meetings.
func (t *speechTools) Voice(ctx context.Context, data []byte, language string, seconds float64, progress func(float64)) (hostworker.VoiceText, error) {
	c, err := t.connect(ctx)
	if err != nil {
		return hostworker.VoiceText{}, speechengine.Problem(err)
	}
	defer c.Close()
	r := speechengine.Recognizer{Client: c, ProgramHome: t.program}
	tr, err := r.Voice(ctx, data, language, seconds, progress)
	if err != nil {
		switch speechengine.Problem(err) {
		case "audio_unreadable", "decoder_missing", "too_long":
			err = errors.Join(hostworker.ErrSpeechRecording, err)
		}
		return hostworker.VoiceText{}, err
	}
	return hostworker.VoiceText{Text: strings.TrimSpace(tr.Text), Language: tr.Language, Model: strings.Join(tr.Models, ","), ProcessedMs: int(math.Round(tr.ProcessedSeconds * 1000))}, nil
}
