package hostworker

import (
	"log/slog"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
)

func TestLocalWorkRecoverClosesAWriterOfTheLastProcessAsUnknown(t *testing.T) {
	b, journal, start, now := newLocalWorkFixture(t)
	ctx := t.Context()
	if _, err := b.Accept(ctx, start); err != nil {
		t.Fatal(err)
	}
	status := workleasev1.StatusRequest{Header: start.Header, Attempt: start.Attempt, LocalVersion: start.LocalVersion}
	if _, err := b.BeginWrite(ctx, status, 1, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewLocalWorkLedger(ctx, journal, b.host, func() time.Time { return *now })
	if err != nil {
		t.Fatal(err)
	}
	rt := &LocalWorkRuntime{ledger: restarted, clock: restarted.clock, log: slog.New(slog.DiscardHandler)}
	rt.Recover(ctx)
	state, err := restarted.Status(ctx, status)
	if err != nil || state.Terminal == nil || state.Terminal.EndState != workleasev1.OutcomeUnknown || state.Terminal.ObservedUsage.Known {
		t.Fatalf("after restart: %+v, %v; want an unknown outcome", state, err)
	}
	rt.Recover(ctx)
	again, err := restarted.Status(ctx, status)
	if err != nil || again.Version != state.Version {
		t.Fatalf("second recover changed the attempt: %+v, %v", again, err)
	}
}
