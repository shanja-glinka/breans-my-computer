package codexappserver

import (
	"errors"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// TestAStalledWriteKillsTheServer: a server that stops reading its stdin is killed after the write timeout, the call returns
// ErrServerExited instead of holding the caller, and the process is gone (review F09).
func TestAStalledWriteKillsTheServer(t *testing.T) {
	runner := &fakeRunner{handle: handshakeThen(func(f *fakeSession, req wireLine) {
		if req.Method == "turn/start" {
			<-f.done // the server never takes this line
		}
	})}
	l, err := NewLauncher(Config{Sessions: runner, HandshakeTimeout: time.Second, WriteTimeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := l.Launch(t.Context(), specFor())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	start := time.Now()
	_, err = srv.StartTurn(t.Context(), "thread-1", ports.TurnInput{ClientMessageID: "c1", Text: "hi"})
	if !errors.Is(err, ports.ErrServerExited) {
		t.Fatalf("stalled write: %v", err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("the stalled write held the caller for %v", took)
	}
	// A refused write returns before asynchronous termination is joined.
	select {
	case <-srv.Done():
	case <-time.After(2 * time.Second):
		t.Fatalf("the server did not end")
	}
	f := runner.only(t)
	f.mu.Lock()
	kills := f.kills
	f.mu.Unlock()
	if kills == 0 {
		t.Fatalf("the stalled server was not killed")
	}
}

// TestAQueuedWriteKeepsTheSameDeadline: a write that waits behind a stalled one is bounded by its own deadline too, and neither
// caller waits for the process to be reaped (review F1B-13).
func TestAQueuedWriteKeepsTheSameDeadline(t *testing.T) {
	runner := &fakeRunner{handle: handshakeThen(func(f *fakeSession, req wireLine) {
		if req.Method == "turn/start" || req.Method == "turn/steer" {
			<-f.done
		}
	})}
	l, err := NewLauncher(Config{Sessions: runner, HandshakeTimeout: time.Second, WriteTimeout: 150 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := l.Launch(t.Context(), specFor())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	start := time.Now()
	errs := make(chan error, 2)
	go func() {
		_, err := srv.StartTurn(t.Context(), "thread-1", ports.TurnInput{ClientMessageID: "c1", Text: "a"})
		errs <- err
	}()
	go func() {
		_, err := srv.SteerTurn(t.Context(), "thread-1", "turn-1", ports.TurnInput{ClientMessageID: "c2", Text: "b"})
		errs <- err
	}()
	for range 2 {
		if err := <-errs; err == nil {
			t.Fatalf("a write to a stalled server succeeded")
		}
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("the writes took %v, past their deadline", took)
	}
}

// TestAStalledWriteFailsThePendingCallsAtOnce: when a write stalls, a call already waiting for its response fails with
// ErrServerExited at the timeout, and a reply the process writes afterwards does not make it succeed (review F1B-13).
func TestAStalledWriteFailsThePendingCallsAtOnce(t *testing.T) {
	release := make(chan struct{})
	runner := &fakeRunner{handle: handshakeThen(func(f *fakeSession, req wireLine) {
		switch req.Method {
		case "thread/turns/list":
			// Answered only after the stall: a late reply of a fenced server.
			go func() {
				<-release
				f.emit(`{"id":` + string(req.ID) + `,"result":{"data":[]}}`)
			}()
		case "turn/start":
			<-f.done
		}
	})}
	l, err := NewLauncher(Config{Sessions: runner, HandshakeTimeout: time.Second, WriteTimeout: 150 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := l.Launch(t.Context(), specFor())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	pending := make(chan error, 1)
	go func() {
		_, err := srv.UserMessages(t.Context(), "thread-1")
		pending <- err
	}()
	time.Sleep(50 * time.Millisecond)
	if _, err := srv.StartTurn(t.Context(), "thread-1", ports.TurnInput{ClientMessageID: "c1", Text: "a"}); !errors.Is(err, ports.ErrServerExited) {
		t.Fatalf("stalled write: %v", err)
	}
	close(release)
	select {
	case err := <-pending:
		if !errors.Is(err, ports.ErrServerExited) {
			t.Fatalf("the pending call was not failed by the stall: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("the pending call still waits")
	}
}
