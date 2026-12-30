//go:build live

package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/breans-speech/client"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/speechv1"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/speechengine"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

var (
	liveService = flag.String("speech.exe", "", "absolute path of the matching speech executable")
	liveWAV     = flag.String("speech.wav", "", "dictation recording")
)

// TestLiveDictation exercises the worker's on-demand startup, Work core attachment
// and real dictation in a private instance. Never use an existing installation here.
func TestLiveDictation(t *testing.T) {
	if *liveService == "" || *liveWAV == "" {
		t.Skip("set -speech.exe, -speech.wav")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	home := filepath.Join(t.TempDir(), "speech")
	tools := &speechTools{home: home, personal: true, log: slog.Default(), verify: func(context.Context) (string, error) { return *liveService, nil }}
	if err := tools.prepare(ctx); err != nil {
		t.Fatal(err)
	}
	tools.ready.Store(true)
	loops := hostworker.NewLoops(ctx)
	core := &workCoreSupervisor{}
	tools.share(loops, core)
	defer func() {
		loops.Stop()
		loops.Join()
		stop, done := context.WithTimeout(context.Background(), 15*time.Second)
		defer done()
		if err := client.Stop(stop, home); err != nil {
			t.Error(err)
		}
	}()
	if len(core.Env) != 1 {
		t.Fatal("no wake-up socket")
	}
	c, err := speechengine.Attach(ctx, strings.TrimPrefix(core.Env[0], speechengine.WorkerSocket+"="))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	wav, err := os.ReadFile(*liveWAV)
	if err != nil {
		t.Fatal(err)
	}
	text, err := tools.Recognize(ctx, wav, "ru")
	if err != nil || strings.TrimSpace(text) == "" {
		t.Fatalf("dictation: %v, %d bytes", err, len(text))
	}
	status, err := c.Status(ctx)
	if err != nil || !status.Ready || status.PendingResults != 0 || status.Version != speechengine.Version() {
		t.Fatalf("service after dictation: %v, ready=%t pending=%d", err, status.Ready, status.PendingResults)
	}
	t.Logf("service %s, %d characters, no pending results", status.Version, len([]rune(text)))
}

type liveVoiceCore struct {
	wav    []byte
	sent   bool
	beats  atomic.Int32
	answer chan speechv1.AnswerBody
}

func (f *liveVoiceCore) PollSpeech(ctx context.Context, b speechv1.PollBody) (speechv1.PollResponse, error) {
	out := speechv1.PollResponse{Voice: true}
	switch {
	case b.Working != nil:
		if b.Voice && b.Working.Kind == speechv1.KindVoice {
			f.beats.Add(1)
		}
	case b.Voice && b.State == speechv1.StateReady && !f.sent:
		f.sent = true
		out.Recording = &speechv1.Lease{Kind: speechv1.KindVoice, ID: "voice", LeaseID: "lease"}
		out.MaxSeconds = 180
		out.Language = "ru"
	default:
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
	return out, ctx.Err()
}

func (f *liveVoiceCore) SpeechRecording(context.Context, speechv1.Lease) ([]byte, error) {
	return f.wav, nil
}

func (f *liveVoiceCore) AnswerSpeech(_ context.Context, b speechv1.AnswerBody) error {
	f.answer <- b
	return nil
}

// TestLiveVoice starts with an empty private home, including the engine catalogue's download path.
func TestLiveVoice(t *testing.T) {
	if *liveService == "" || *liveWAV == "" {
		t.Skip("set -speech.exe and -speech.wav")
	}
	data, err := os.ReadFile(*liveWAV)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(t.TempDir(), "speech")
	tools := &speechTools{home: home, personal: true, log: slog.Default(), verify: func(context.Context) (string, error) { return *liveService, nil }}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	core := &liveVoiceCore{wav: data, answer: make(chan speechv1.AnswerBody, 1)}
	done := make(chan struct{})
	go func() { defer close(done); hostworker.NewSpeech(core, tools, true, slog.Default()).Run(ctx) }()
	defer func() {
		cancel()
		<-done
		stop, finish := context.WithTimeout(context.Background(), 15*time.Second)
		defer finish()
		if err := client.Stop(stop, home); err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case b := <-core.answer:
		t.Logf("voice: bytes=%d language=%q model=%q processed_ms=%d renewals=%d failure=%q", len(b.Text), b.Language, b.Model, b.ProcessedMs, core.beats.Load(), b.Failure)
		if b.Kind != speechv1.KindVoice || b.Failure != "" || strings.TrimSpace(b.Text) == "" || b.ProcessedMs <= 0 || b.Language == "" || b.Model == "" || core.beats.Load() < 1 {
			t.Fatal("incomplete voice answer")
		}
	}
}

// TestLiveManagedSpeech uses only a supplied synthetic recording and a
// previously enrolled account. It may never launch a local program.
func TestLiveManagedSpeech(t *testing.T) {
	if *liveWAV == "" {
		t.Skip("set -speech.wav")
	}
	socket, err := speechengine.ManagedSocket()
	if err != nil || socket == "" {
		t.Fatal("missing enrollment", err)
	}
	data, err := os.ReadFile(*liveWAV)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	tools := &speechTools{managed: socket, home: t.TempDir(), log: slog.Default()}
	if err := tools.prepare(ctx); err != nil {
		t.Fatal(err)
	}
	tools.ready.Store(true)
	loops := hostworker.NewLoops(ctx)
	core := &workCoreSupervisor{}
	tools.share(loops, core)
	defer loops.Join()
	defer loops.Stop()
	if len(core.Env) != 1 {
		t.Fatal("missing wake socket")
	}
	c, err := speechengine.Attach(ctx, strings.TrimPrefix(core.Env[0], speechengine.WorkerSocket+"="))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	tr, err := tools.Voice(ctx, data, "ru", 180, nil)
	if err != nil || tr.ProcessedMs == 0 || !strings.Contains(tr.Model, "tinyasr") || strings.TrimSpace(tr.Text) == "" {
		t.Fatal("voice", tr.Model, tr.ProcessedMs, err)
	}
	text, err := tools.Recognize(ctx, data, "ru")
	if err != nil || strings.TrimSpace(text) == "" {
		t.Fatal("dictation", err)
	}
	rec := speechengine.Recognizer{Client: c}
	if lines, err := rec.TranscribeFile(ctx, *liveWAV); err != nil || len(lines) == 0 {
		t.Fatal("recording", err)
	}
	t.Logf("model=%s processed_ms=%d dictation_chars=%d", tr.Model, tr.ProcessedMs, len([]rune(text)))
}
