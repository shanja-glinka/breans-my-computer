package main

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

func TestAssistantSessionsStopOnInternalRestart(t *testing.T) {
	t.Parallel()
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	loops := hostworker.NewLoops(parent)
	assistant := hostworker.NewAssistantLoops(hostworker.AssistantLoopsConfig{Root: t.TempDir()})
	if err := startAssistantSessions(loops, assistant, slog.Default()); err != nil {
		t.Fatal(err)
	}
	loops.Stop()
	joined := make(chan struct{})
	go func() {
		loops.Join()
		close(joined)
	}()
	select {
	case <-joined:
		if parent.Err() != nil {
			t.Fatal("restart cancelled the parent")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("internal restart waited for an external signal")
	}
}
