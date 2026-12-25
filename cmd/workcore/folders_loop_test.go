package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksqlite"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// countingFolderLink counts the polls and answers each with the fixed active flag or error.
type countingFolderLink struct {
	polls  atomic.Int64
	active bool
	err    error
}

func (l *countingFolderLink) PollFolders(context.Context, int) (workstate.FolderPoll, error) {
	l.polls.Add(1)
	if l.err != nil {
		return workstate.FolderPoll{}, l.err
	}
	return workstate.FolderPoll{Active: l.active}, nil
}

func (l *countingFolderLink) AnswerFolder(context.Context, workstate.FolderAnswer) error { return nil }

// runFoldersFor runs the folder loop of a fresh store against link for d, and returns the log it wrote.
func runFoldersFor(t *testing.T, link workstate.FolderLink, d time.Duration) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := worksqlite.Open(context.Background(), dir, clock.NewSystem())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	var logs bytes.Buffer
	cfg := config.WorkCoreConfig{CommandPoll: 150 * time.Millisecond, FolderPollActive: 5 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	if err := runFolders(ctx, store, link, cfg, slog.New(slog.NewTextHandler(&logs, nil))); err != nil {
		t.Fatalf("runFolders: %v", err)
	}
	return logs.String()
}

// TestFolderLoopPollsFasterWhileCoreSaysActive: the loop polls on the command poll interval while nobody waits, and on
// WORKCORE_FOLDER_POLL_ACTIVE for as long as Core says an owner is waiting for answers (IMPL-070, D-127).
func TestFolderLoopPollsFasterWhileCoreSaysActive(t *testing.T) {
	idle := &countingFolderLink{}
	runFoldersFor(t, idle, 400*time.Millisecond)
	busy := &countingFolderLink{active: true}
	runFoldersFor(t, busy, 400*time.Millisecond)
	if idle.polls.Load() < 1 || idle.polls.Load() > 3 {
		t.Fatalf("idle loop polled %d times in 400ms with a 150ms interval", idle.polls.Load())
	}
	if busy.polls.Load() < 15 {
		t.Fatalf("active loop polled %d times in 400ms with a 5ms interval after the first 150ms", busy.polls.Load())
	}
}

// TestFolderLoopLogsARepeatedCoreFailureOnce: the same failure on every poll is one log line, and nothing but the error text
// of the call is in it.
func TestFolderLoopLogsARepeatedCoreFailureOnce(t *testing.T) {
	link := &countingFolderLink{active: true, err: errors.New("poll folder requests: core down")}
	logs := runFoldersFor(t, link, 500*time.Millisecond)
	if n := strings.Count(logs, "folder requests: core call failed"); n != 1 {
		t.Fatalf("logged %d times:\n%s", n, logs)
	}
}
