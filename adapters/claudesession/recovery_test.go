package claudesession

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func (h *harness) writeJournal(id, raw string) {
	h.t.Helper()
	if err := os.WriteFile(h.journalFile(h.cwd, id), []byte(raw), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) writeReadyJournal(id, raw string) {
	h.t.Helper()
	h.writeJournal(id, lineOf(map[string]string{"type": "mode", "sessionId": id})+"\n"+raw)
}

func (h *harness) ackOpening(f *fakeSession, inputID string) {
	h.t.Helper()
	f.send(lifecycle(inputID, "started"))
	nextEventKind(h.t, h.srv.Events(), ports.AgentTurnStarted)
	ev := nextEventKind(h.t, h.srv.Events(), ports.AgentUserMessageCompleted)
	if ev.ClientMessageID != inputID {
		h.t.Fatalf("receipt %+v, want %s", ev, inputID)
	}
}

func waitValue[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(3 * time.Second):
		t.Fatal("operation did not finish")
		var zero T
		return zero
	}
}

func closeWithinTest(t *testing.T, srv *server) {
	t.Helper()
	closed := make(chan error, 1)
	go func() { closed <- srv.Close() }()
	if err := waitValue(t, closed); err != nil {
		t.Fatal(err)
	}
}

func TestProcessExitWithUnconfirmedInputsUsesJournal(t *testing.T) {
	tests := []struct {
		name         string
		openingAcked bool
		journal      string
		seen         []ports.ThreadUserMessage
	}{
		{name: "opening absent", journal: "null\n"},
		{
			name:    "opening recorded",
			journal: `{"type":"user","uuid":"u1","turnAttributionKey":"u1","promptId":"p1","message":{"content":"hi"}}`,
			seen:    []ports.ThreadUserMessage{{ClientMessageID: "u1", TurnID: "u1", TurnStatus: "failed"}},
		},
		{
			name:         "steer absent",
			openingAcked: true,
			journal:      `{"type":"user","uuid":"u1","turnAttributionKey":"u1","promptId":"p1","message":{"content":"hi"}}`,
			seen:         []ports.ThreadUserMessage{{ClientMessageID: "u1", TurnID: "u1", TurnStatus: "failed"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, 20*time.Millisecond)
			id := h.startThread()
			h.startTurn(id, "u1", "hi")
			f := h.runner.session(t, 0)
			if tt.openingAcked {
				h.ackOpening(f, "u1")
				if _, err := h.srv.SteerTurn(t.Context(), id, "u1", ports.TurnInput{ClientMessageID: "u2", Text: "more"}); err != nil {
					t.Fatal(err)
				}
			}
			h.writeReadyJournal(id, tt.journal)
			f.send(resultLine("success", false, 1, 0, 0, 1))
			f.die()
			nextEventKind(t, h.srv.Events(), ports.AgentTokenUsage)
			ev := nextEventKind(t, h.srv.Events(), ports.AgentTurnCompleted)
			if ev.Status != "lost" || ev.Error != errUnconfirmedInput || ev.TurnID != "u1" {
				t.Fatalf("process loss: %+v", ev)
			}
			msgs, err := h.srv.UserMessages(t.Context(), id)
			if err != nil || !slices.Equal(msgs, tt.seen) {
				t.Fatalf("journal messages = %+v, %v, want %+v", msgs, err, tt.seen)
			}
		})
	}
}

func TestResumeNullDoesNotCountAsEvidence(t *testing.T) {
	h := newHarness(t, time.Hour)
	const id = "checked-journal"
	h.writeReadyJournal(id, "")
	h.runner.onStart = func(f *fakeSession, _ ports.Process) {
		f.emit("null")
		f.die()
	}
	if err := h.srv.ResumeThread(t.Context(), id, ports.ThreadSpec{Cwd: h.cwd}); !errors.Is(err, errProcessExited) {
		t.Fatalf("ResumeThread after null and exit: %v", err)
	}
}

func TestResumeRequiresMatchingJournalSession(t *testing.T) {
	tests := map[string]string{
		"empty":      "",
		"null":       "null\n",
		"foreign":    `{"type":"mode","sessionId":"some-other-id"}`,
		"unlabelled": `{"type":"user","uuid":"opening","turnAttributionKey":"opening","message":{"content":"hi"}}`,
		"invalid":    `{"sessionId":"our-id"`,
	}
	for name, contents := range tests {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, time.Hour)
			const id = "our-id"
			h.writeJournal(id, contents)
			err := h.srv.ResumeThread(t.Context(), id, ports.ThreadSpec{Cwd: h.cwd})
			if !errors.Is(err, ports.ErrThreadNotFound) || h.runner.count() != 0 {
				t.Fatalf("resume without matching session evidence: %v, starts=%d", err, h.runner.count())
			}
			if _, err := h.srv.UserMessages(t.Context(), id); !errors.Is(err, ports.ErrThreadNotFound) {
				t.Fatalf("UserMessages without matching session evidence: %v", err)
			}
		})
	}
}

func TestDuplicateFenceRestoredFromJournalOnResume(t *testing.T) {
	for _, respawn := range []bool{false, true} {
		name := "after host restart"
		if respawn {
			name = "after CLI exit"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 20*time.Millisecond)
			spec := ports.ThreadSpec{Cwd: h.cwd}
			id := "persisted-session"
			procIndex := 0
			if respawn {
				id = h.startThread()
				procIndex = 1
				h.startTurn(id, "live-opening", "hi")
				f := h.runner.session(t, 0)
				h.ackOpening(f, "live-opening")
				f.die()
				untilCompleted(t, h.srv.Events())
			}
			h.writeReadyJournal(id, `
{"type":"user","uuid":"persisted-opening","turnAttributionKey":"persisted-opening","promptId":"p1","message":{"content":"hi"}}
{"type":"attachment","parentUuid":"unknown","attachment":{"type":"queued_command","source_uuid":"persisted-steer"}}
{"type":"user","sessionId":"foreign","uuid":"fresh","turnAttributionKey":"fresh","message":{"content":"ignore me"}}
`)
			if !respawn {
				if err := h.srv.ResumeThread(t.Context(), id, spec); err != nil {
					t.Fatal(err)
				}
			}
			first := ports.TurnInput{ClientMessageID: "persisted-opening", Text: "duplicate"}
			if _, err := h.srv.StartTurn(t.Context(), id, first); !errors.Is(err, errDuplicateInput) {
				t.Fatalf("duplicate persisted opener: %v", err)
			}
			f := h.runner.session(t, procIndex)
			if len(f.inputs()) != 0 {
				t.Fatal("duplicate opener reached stdin")
			}
			if respawn {
				started := ports.TurnInput{ClientMessageID: "live-opening", Text: "duplicate witnessed in previous CLI"}
				if _, err := h.srv.StartTurn(t.Context(), id, started); !errors.Is(err, errDuplicateInput) {
					t.Fatalf("duplicate observed in prior process: %v", err)
				}
			}
			h.startTurn(id, "fresh", "new input")
			queued := ports.TurnInput{ClientMessageID: "persisted-steer", Text: "duplicate"}
			if _, err := h.srv.SteerTurn(t.Context(), id, "fresh", queued); !errors.Is(err, errDuplicateInput) {
				t.Fatalf("duplicate unattributed but recorded steer: %v", err)
			}
			if n := len(f.inputs()); n != 1 {
				t.Fatalf("expected only the fresh message, got %d stdin writes", n)
			}
		})
	}
}

func TestResumeRecognizesMissingSessionBeforeAndAfterWindow(t *testing.T) {
	for _, late := range []bool{false, true} {
		name := "early"
		if late {
			name = "late"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 20*time.Millisecond)
			const id = "stale-journal"
			h.writeReadyJournal(id, "")
			refuse := func(f *fakeSession) {
				f.send(resultLine("error_during_execution", true, 0, 0, 0, 0))
				f.emit(missingSessionLine + id)
				f.die()
			}
			if !late {
				h.runner.onStart = func(f *fakeSession, _ ports.Process) { refuse(f) }
			}
			spec := ports.ThreadSpec{Cwd: h.cwd}
			err := h.srv.ResumeThread(t.Context(), id, spec)
			if late {
				if err != nil {
					t.Fatal(err)
				}
				th := h.srv.find(id)
				th.mu.Lock()
				done := th.proc.done
				th.mu.Unlock()
				refuse(h.runner.session(t, 0))
				waitValue(t, done)
				if _, err := h.srv.StartTurn(t.Context(), id, ports.TurnInput{ClientMessageID: "u1", Text: "hi"}); !errors.Is(err, ports.ErrThreadNotFound) {
					t.Fatalf("StartTurn after late refusal: %v", err)
				}
				err = h.srv.ResumeThread(t.Context(), id, spec)
			}
			if !errors.Is(err, ports.ErrThreadNotFound) || h.runner.count() != 1 {
				t.Fatalf("resume refused: err=%v, starts=%d", err, h.runner.count())
			}
		})
	}
}

func TestCloseReturnsAfterCancelledResume(t *testing.T) {
	h := newHarness(t, time.Hour)
	h.runner.silent = true
	const id = "cancelled-resume"
	h.writeReadyJournal(id, "")
	starting := make(chan *fakeSession, 1)
	h.runner.onStart = func(f *fakeSession, _ ports.Process) { starting <- f }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	got := make(chan error, 1)
	go func() {
		got <- h.srv.ResumeThread(ctx, id, ports.ThreadSpec{Cwd: h.cwd, BaseInstructions: "system"})
	}()
	proc := waitValue(t, starting)
	cancel()
	if err := waitValue(t, got); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled resume: %v", err)
	}
	select {
	case <-proc.reaped:
	default:
		t.Fatal("cancelled resume returned before reaping its process")
	}
	if h.srv.find(id) != nil {
		t.Fatal("cancelled resume kept its thread")
	}
	if files, err := os.ReadDir(h.srv.privDir); err != nil || len(files) != 0 {
		t.Fatalf("cancelled resume kept thread files: %v, %v", files, err)
	}
	closeWithinTest(t, h.srv)
}

func TestCloseReturnsAfterConcurrentResumes(t *testing.T) {
	for _, cancelFirst := range []bool{false, true} {
		name := "share running process"
		if cancelFirst {
			name = "replace cancelled creator"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 20*time.Millisecond)
			const id = "concurrent-resume"
			h.writeReadyJournal(id, "")
			firstStart := make(chan struct{})
			releaseFirst := make(chan struct{})
			var starts atomic.Int32
			h.runner.onStart = func(f *fakeSession, _ ports.Process) {
				if starts.Add(1) == 1 {
					close(firstStart)
					select {
					case <-releaseFirst:
					case <-f.done:
					}
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			spec := ports.ThreadSpec{Cwd: h.cwd, BaseInstructions: "system"}
			one, two := make(chan error, 1), make(chan error, 1)
			go func() { one <- h.srv.ResumeThread(ctx, id, spec) }()
			waitValue(t, firstStart)
			go func() { two <- h.srv.ResumeThread(t.Context(), id, spec) }()
			if cancelFirst {
				cancel()
			}
			close(releaseFirst)
			firstErr, secondErr := waitValue(t, one), waitValue(t, two)
			wantProcs := 1
			var wantFirst error
			if cancelFirst {
				wantProcs = 2
				wantFirst = context.Canceled
			}
			if !errors.Is(firstErr, wantFirst) || secondErr != nil || h.runner.count() != wantProcs {
				t.Fatalf("concurrent resumes: errors %v, %v, starts %d, want %d", firstErr, secondErr, h.runner.count(), wantProcs)
			}
			argv := h.runner.process(t, wantProcs-1).Argv
			requireMode(t, valueOf(t, argv, "--mcp-config"), 0o600)
			requireMode(t, valueOf(t, argv, "--system-prompt-file"), 0o600)
			closeWithinTest(t, h.srv)
			for i := range wantProcs {
				waitValue(t, h.runner.session(t, i).reaped)
			}
		})
	}
}

func TestCloseReapsProcessReturnedDuringShutdown(t *testing.T) {
	h := newHarness(t, time.Hour)
	const id = "still-starting"
	h.writeReadyJournal(id, "")
	starting, release := make(chan *fakeSession, 1), make(chan struct{})
	h.runner.onStart = func(f *fakeSession, _ ports.Process) {
		starting <- f
		select {
		case <-release:
		case <-t.Context().Done():
		}
	}
	resumed := make(chan error, 1)
	go func() { resumed <- h.srv.ResumeThread(t.Context(), id, ports.ThreadSpec{Cwd: h.cwd}) }()
	proc := waitValue(t, starting)
	closed := make(chan error, 1)
	go func() { closed <- h.srv.Close() }()
	waitValue(t, h.srv.stop.Done())
	close(release)
	if err := waitValue(t, resumed); !errors.Is(err, ports.ErrServerExited) {
		t.Fatalf("resume during Close: %v", err)
	}
	if err := waitValue(t, closed); err != nil {
		t.Fatal(err)
	}
	select {
	case <-proc.reaped:
	default:
		t.Fatal("Close returned before reaping process")
	}
}
