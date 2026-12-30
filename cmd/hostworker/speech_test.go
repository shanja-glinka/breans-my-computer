package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/breans-speech/client"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/speechengine"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

func TestSpeechPolicyAndDemand(t *testing.T) {
	for name, personal := range map[string]bool{"server": false, "personal": true} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			marker := filepath.Join(root, "started")
			program := filepath.Join(root, "speech")
			if err := os.WriteFile(program, []byte("#!/bin/sh\ntouch \""+marker+"\"\nexit 1\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			tools := &speechTools{home: filepath.Join(root, "speech-home"), personal: personal, log: slog.New(slog.DiscardHandler), verify: func(context.Context) (string, error) { return program, nil }}
			if tools.Ready() {
				t.Fatal("ready before verification")
			}
			if _, err := tools.Recognize(t.Context(), nil, ""); !errors.Is(err, speechengine.Failure("preparing")) {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if err := tools.Prepare(ctx); err != nil || !tools.Ready() {
				t.Fatal(err)
			}
			if info, err := os.Lstat(tools.home); err != nil || info.Mode().Perm() != 0o700 {
				t.Fatal(err)
			}
			b, err := os.ReadFile(filepath.Join(tools.home, "policy.toml"))
			if err != nil {
				t.Fatal(err)
			}
			want := "allow_downloads = true\n"
			if !personal {
				want = "allowed_engines = [\"tinyasr\"]\nallow_downloads = false\nmemory_cap_mb = 500\n"
			}
			if string(b) != want {
				t.Fatalf("policy %q", b)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatal("started before demand")
			}
			if _, err := tools.Recognize(ctx, nil, ""); err == nil {
				t.Fatal("unexpected success")
			}
			if _, err := os.Stat(marker); err != nil {
				t.Fatal("service not started", err)
			}
		})
	}
}

type failedSpeech string

func (f failedSpeech) Transcribe(context.Context, io.Reader, client.Request, func(client.Job)) (client.Job, error) {
	return client.Job{}, &client.Error{Code: string(f), Message: "sensitive detail"}
}
func (failedSpeech) Confirm(context.Context, string) error { return nil }

func TestSpeechFailureProtocol(t *testing.T) {
	for code, recording := range map[string]bool{"audio_unreadable": true, "decoder_missing": false, "engine_failed": false, "queue_full": false} {
		_, err := recognizeDictation(t.Context(), speechengine.Recognizer{Client: failedSpeech(code)}, nil, "ru")
		if err == nil || errors.Is(err, hostworker.ErrSpeechRecording) != recording || strings.Contains(err.Error(), "sensitive") {
			t.Fatalf("%s: %v", code, err)
		}
	}
}

func TestPreparingSpeechDoesNotStartUnverifiedPrograms(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	tools := &speechTools{
		home: filepath.Join(t.TempDir(), "speech"),
		log:  slog.New(slog.DiscardHandler),
		verify: func(ctx context.Context) (string, error) {
			close(started)
			<-ctx.Done()
			return "", ctx.Err()
		},
	}
	done := make(chan error, 1)
	go func() { done <- tools.Prepare(ctx) }()
	<-started
	if tools.Ready() {
		t.Fatal("unverified service ready")
	}
	loops := hostworker.NewLoops(ctx)
	core := &workCoreSupervisor{}
	tools.share(loops, core)
	defer loops.Join()
	defer loops.Stop()
	if len(core.Env) != 1 {
		t.Fatal("missing wake-up address")
	}
	address := strings.TrimPrefix(core.Env[0], speechengine.WorkerSocket+"=")
	if _, err := speechengine.Attach(ctx, address); !errors.Is(err, speechengine.Failure("preparing")) {
		t.Fatal(err)
	}
	if _, err := tools.Recognize(ctx, nil, ""); !errors.Is(err, speechengine.Failure("preparing")) {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := os.Lstat(tools.home); !os.IsNotExist(err) {
		t.Fatal("unverified service touched state")
	}
}

func TestManagedSpeechNeverStartsLocalProgram(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	tools := &speechTools{managed: filepath.Join(t.TempDir(), "missing.sock"), verify: func(context.Context) (string, error) {
		t.Fatal("unexpected local executable")
		return "", nil
	}}
	if err := tools.prepare(ctx); err == nil {
		t.Fatal("accepted missing socket")
	}
	tools.ready.Store(true)
	if _, err := tools.connect(ctx); err == nil {
		t.Fatal("connected to missing socket")
	}
}
