package workbridge

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// fixedAttempts names one open creation attempt for the work "work-1" and none for another.
type fixedAttempts struct {
	attempt int64
	open    bool
	err     error
}

// CreationAttempt returns the configured attempt.
func (f fixedAttempts) CreationAttempt(context.Context, string) (attempt int64, open bool, err error) {
	return f.attempt, f.open, f.err
}

// newAttemptBridge returns a bridge that registers with the creation attempts of src.
func newAttemptBridge(t *testing.T, answer func(w http.ResponseWriter, c call), src CreationAttempts) (*Bridge, *fakeCore) {
	t.Helper()
	srv, fc := newFakeCore(t, answer)
	b, err := New(machinehttp.NewClient(srv.URL, 2e9, headerSigner{}), testHost, fixedStates{st: testState("7")}, WithCreationAttempts(src))
	if err != nil {
		t.Fatalf("new bridge: %v", err)
	}
	return b, fc
}

// registered answers every registration.
func registered(w http.ResponseWriter, _ call) {
	machinehttp.WriteJSON(w, http.StatusOK, workbridgev1.RegisterResponse{Header: wire.V1(), WorkID: "work-1", ConfigRevision: "7"})
}

// TestRegisterCarriesTheOpenCreationAttempt checks IMPL-067 B5: a registration of a work with an open creation attempt
// names the attempt; a rebind, a work with no open attempt and a bridge without the option name none.
func TestRegisterCarriesTheOpenCreationAttempt(t *testing.T) {
	ctx := context.Background()
	w := testState("7").Work
	b, fc := newAttemptBridge(t, registered, fixedAttempts{attempt: 4, open: true})
	if err := b.Register(ctx, w); err != nil {
		t.Fatalf("register: %v", err)
	}
	if got := fc.calls[0].body["creationAttempt"]; got != float64(4) {
		t.Fatalf("creationAttempt = %v, want 4", got)
	}
	if err := b.Rebind(ctx, w); err != nil {
		t.Fatalf("rebind: %v", err)
	}
	if _, ok := fc.calls[1].body["creationAttempt"]; ok {
		t.Fatal("a rebind named a creation attempt")
	}
	none, fcNone := newAttemptBridge(t, registered, fixedAttempts{})
	if err := none.Register(ctx, w); err != nil {
		t.Fatalf("register without attempt: %v", err)
	}
	if _, ok := fcNone.calls[0].body["creationAttempt"]; ok {
		t.Fatal("a work with no open attempt named one")
	}
	srv, plain := newFakeCore(t, registered)
	if err := newBridge(t, srv, fixedStates{st: testState("7")}).Register(ctx, w); err != nil {
		t.Fatalf("plain register: %v", err)
	}
	if _, ok := plain.calls[0].body["creationAttempt"]; ok {
		t.Fatal("a bridge without the option named an attempt")
	}
}

// TestRegisterFailsWhenTheCreationAttemptCannotBeRead checks that a registration is not sent, and so not taken for a
// plain one, when the memo of the attempt cannot be read.
func TestRegisterFailsWhenTheCreationAttemptCannotBeRead(t *testing.T) {
	b, fc := newAttemptBridge(t, registered, fixedAttempts{err: errors.New("disk")})
	if err := b.Register(context.Background(), testState("7").Work); err == nil || len(fc.calls) != 0 {
		t.Fatalf("err = %v, calls = %d; want an error and no call", err, len(fc.calls))
	}
}

// TestRegisterKeepsCreationClosedAndBoundElsewhereDistinguishable checks that the answers a closed creation produces keep
// their wire code, so the creation registrar can tell them from a transient failure.
func TestRegisterKeepsCreationClosedAndBoundElsewhereDistinguishable(t *testing.T) {
	closed, _ := newAttemptBridge(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteError(w, wire.NewError(workbridgev1.CodeCreationClosed, "closed"))
	}, fixedAttempts{attempt: 1, open: true})
	err := closed.Register(context.Background(), testState("7").Work)
	if we, ok := errors.AsType[*wire.Error](err); !ok || we.Code != workbridgev1.CodeCreationClosed {
		t.Fatalf("err = %v, want the creation_closed wire error", err)
	}
	if _, final := errors.AsType[*workstate.RefusedError](err); final {
		t.Fatal("creation_closed must reach the registrar as a wire error, not a final refusal")
	}
	elsewhere, _ := newAttemptBridge(t, func(w http.ResponseWriter, _ call) {
		machinehttp.WriteError(w, wire.NewError(workbridgev1.CodeBoundElsewhere, "other host"))
	}, fixedAttempts{attempt: 1, open: true})
	if err := elsewhere.Register(context.Background(), testState("7").Work); !errors.Is(err, workstate.ErrBoundElsewhere) {
		t.Fatalf("err = %v, want bound elsewhere", err)
	}
}
