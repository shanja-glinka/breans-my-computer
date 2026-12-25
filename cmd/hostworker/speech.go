package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/speechengine"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// speechTools recognises dictated recordings with the pinned speech programs under root (D-225).
type speechTools struct {
	root, work string
	log        *slog.Logger
}

// Ready implements [hostworker.SpeechRecognizer].
func (t speechTools) Ready() bool {
	_, err := speechengine.Locate(t.root)
	return err == nil
}

// Prepare implements [hostworker.SpeechRecognizer].
func (t speechTools) Prepare(ctx context.Context) error {
	tools, err := speechengine.Ensure(ctx, t.root, webpage.Client(), func(line string) {
		t.log.InfoContext(ctx, "speech tools", slog.String("progress", line))
	})
	if err != nil {
		return err
	}
	return tools.Check(ctx)
}

// Recognize implements [hostworker.SpeechRecognizer].
func (t speechTools) Recognize(ctx context.Context, recording []byte, language string) (string, error) {
	tools, err := speechengine.Locate(t.root)
	if err != nil {
		return "", err
	}
	text, err := speechengine.TranscribeDictation(ctx, tools, recording, language, t.work)
	if errors.Is(err, speechengine.ErrRecording) {
		return "", errors.Join(hostworker.ErrSpeechRecording, err)
	}
	return text, err
}

// newSpeech builds the dictation of this computer, or nil. The installed program of a person's computer always has it and installs the
// recogniser at the owner's first dictation; a server has it only when HOST_SPEECH_DIR names where the recogniser may be installed.
func newSpeech(cfg config.HostWorkerConfig, http *machinehttp.Client, state string, log *slog.Logger) (*hostworker.Speech, error) {
	root, personal := cfg.SpeechDir, cfg.PersonalKeyRoot != ""
	if personal && !cfg.Fake {
		if home := programHome(); home != "" {
			root = speechengine.ToolsRoot(home)
		}
	}
	if _, ok := speechengine.Pins(webpage.Target()); root == "" || !ok {
		return nil, nil //nolint:nilnil // no dictation on this computer is an ordinary configuration
	}
	work := filepath.Join(state, "speech")
	// A recording left by a stop in the middle goes first.
	if err := os.RemoveAll(work); err != nil {
		return nil, fmt.Errorf("clean the dictation directory: %w", err)
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		return nil, fmt.Errorf("make the dictation directory: %w", err)
	}
	return hostworker.NewSpeech(hostclient.NewSpeech(http, cfg.HostID), speechTools{root: root, work: work, log: log}, !personal, log), nil
}
