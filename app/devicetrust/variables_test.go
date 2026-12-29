package devicetrust

import (
	"context"
	"testing"
	"time"

	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

func TestVariableChallengesAreBoundToOnePurposeAndApproval(t *testing.T) {
	b, clock := newBook(t, nil)
	p := approved(t, b)
	id := p.key.ID()
	challenge := func() string {
		ch, refusal := b.VariableChallenge(id)
		if refusal != "" || ch == "" {
			t.Fatal("cannot make challenge")
		}
		return ch
	}
	never := func(string) string { t.Fatal("unexpected access"); return "" }
	reject := func(ch, want string) {
		t.Helper()
		if got := b.WithVariableDevice("host-1", id, ch, never); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	reject(p.challenge(b), ws1.DevicesRefusedChallenge)
	if out := b.Handle(t.Context(), p.open("host-1", challenge())); out.Refusal != ws1.DevicesRefusedChallenge {
		t.Fatal("variable challenge accepted for full access")
	}
	ch := challenge()
	clock.move(challengeFor)
	reject(ch, ws1.DevicesRefusedChallenge)
	ch = challenge()
	if err := b.Forget(id); err != nil {
		t.Fatal(err)
	}
	reject(ch, ws1.DevicesRefusedDevice)
	reject(ch, ws1.DevicesRefusedChallenge)
}

func TestVariableTerminalRevocationStopsWithoutSessionCleanup(t *testing.T) {
	b, _ := newBook(t, nil)
	p := approved(t, b)
	if out := b.Handle(t.Context(), p.open("host-1", p.challenge(b))); out.Refusal != "" {
		t.Fatal(out.Refusal)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	unwatch := b.WatchAccess("c1", b.AccessUntil("c1"), cancel)
	defer unwatch()
	if ctx.Err() != nil {
		t.Fatal("live grant refused")
	}
	if err := New(b.cfg).Forget(p.key.ID()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("terminal revocation left the command running")
	}
}

func TestVariableRevocationStopsBeforeReply(t *testing.T) {
	for _, op := range []string{ws1.DevicesClose, ws1.DevicesForget} {
		t.Run(op, func(t *testing.T) {
			b, _ := newBook(t, nil)
			p := approved(t, b)
			if out := b.Handle(t.Context(), p.open("host-1", p.challenge(b))); out.Refusal != "" {
				t.Fatal(out.Refusal)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			unwatch := b.WatchAccess("c1", b.AccessUntil("c1"), cancel)
			defer unwatch()
			if ctx.Err() != nil {
				t.Fatal("live grant refused")
			}
			out := b.Handle(t.Context(), ws1.DevicesRequest{Op: op, ConversationID: "c1", DeviceID: p.key.ID()})
			if out.Refusal != "" || ctx.Err() != context.Canceled || len(b.Closed()) != 1 {
				t.Fatal("a command survived revocation or shutdown was acknowledged too early")
			}
		})
	}
}

func TestVariableShorterGrantCancelsAcrossRegistration(t *testing.T) {
	b, clock := newBook(t, nil)
	p := approved(t, b)
	open := func(ttl time.Duration) {
		t.Helper()
		if out := b.Handle(t.Context(), p.openFor("host-1", p.challenge(b), ttl)); out.Refusal != "" {
			t.Fatal(out.Refusal)
		}
	}
	open(time.Hour)
	original := b.AccessUntil("c1")
	running, stop := context.WithCancel(t.Context())
	defer stop()
	unwatch := b.WatchAccess("c1", original, stop)
	defer unwatch()
	open(2 * time.Hour)
	if running.Err() != nil {
		t.Fatal("renewal cancelled the original command")
	}
	observed := b.AccessUntil("c1")
	open(time.Minute)
	if running.Err() != context.Canceled || !b.AccessUntil("c1").Equal(clock.now().Add(time.Minute)) {
		t.Fatal("a shorter grant left the command running")
	}
	// The command read the previous grant but registered after replacement.
	late, cancel := context.WithCancel(t.Context())
	defer cancel()
	remove := b.WatchAccess("c1", observed, cancel)
	defer remove()
	if late.Err() != context.Canceled {
		t.Fatal("stale registration survived replacement")
	}
}
