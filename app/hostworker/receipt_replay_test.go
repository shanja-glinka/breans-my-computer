package hostworker

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// replayLink delivers receipts to the Orchestrator side of a test: it refuses
// every receipt of an attempt listed in refuse, fails the next failures calls
// with a transport error, and records what it accepted.
type replayLink struct {
	mu       sync.Mutex
	refuse   map[string]error
	failures int
	accepted []string
}

func (l *replayLink) Register(context.Context, ports.HostRegistration) (result ports.RegistrationResult, lease, pollTimeout time.Duration, err error) {
	return result, lease, pollTimeout, nil
}

func (l *replayLink) Poll(context.Context) (ports.Envelope, bool, error) {
	return ports.Envelope{}, false, nil
}

func (l *replayLink) Heartbeat(context.Context, string, int64) (bool, error) { return false, nil }

func (l *replayLink) Dispatching(context.Context, string, int64) error { return nil }

func (l *replayLink) PollCommands(context.Context) ([]ports.HostCommand, error) { return nil, nil }

func (l *replayLink) UpdateCommand(context.Context, string, ports.HostCommandUpdate) error {
	return nil
}

func (l *replayLink) Receipts(_ context.Context, attemptID string, _ []orch.Receipt) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.refuse[attemptID]; err != nil {
		return err
	}
	if l.failures > 0 {
		l.failures--
		return errors.New("connection refused")
	}
	l.accepted = append(l.accepted, attemptID)
	return nil
}

// replayJournal keeps receipts until they are acknowledged, as the durable
// journal does across a restart; a new worker over it sees the same entries.
type replayJournal struct {
	mu       sync.Mutex
	receipts []orch.Receipt
}

func (j *replayJournal) Begin(context.Context, string, int64) (bool, error) { return true, nil }

func (j *replayJournal) Dispatch(context.Context, string, int64) error { return nil }

func (j *replayJournal) Recover(context.Context) error { return nil }

func (j *replayJournal) Put(_ context.Context, r orch.Receipt) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.receipts = append(j.receipts, r)
	return nil
}

func (j *replayJournal) Pending(context.Context) ([]orch.Receipt, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]orch.Receipt(nil), j.receipts...), nil
}

func (j *replayJournal) Ack(_ context.Context, r orch.Receipt) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	kept := j.receipts[:0]
	for _, p := range j.receipts {
		if p.AttemptID != r.AttemptID || p.Fence != r.Fence || p.Kind != r.Kind || p.Seq != r.Seq {
			kept = append(kept, p)
		}
	}
	j.receipts = kept
	return nil
}

func replayReceipt(attempt string, seq int) orch.Receipt {
	return orch.Receipt{AttemptID: attempt, Kind: orch.ReceiptResult, Seq: seq, Fence: 1, Body: []byte(`{}`)}
}

// A receipt journaled before a hostworker restart is still pending in the new
// worker and is redelivered once the Orchestrator answers again.
func TestReplayRedeliversReceiptAfterRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	j := &replayJournal{}
	if err := j.Put(ctx, replayReceipt("a1", 1)); err != nil {
		t.Fatal(err)
	}
	l := &replayLink{failures: 1}
	w := New(l, Config{Journal: j}, slog.New(slog.DiscardHandler))

	if err := w.Replay(ctx); err == nil {
		t.Fatal("replay during an outage reported success")
	}
	if pending, _ := j.Pending(ctx); len(pending) != 1 {
		t.Fatalf("receipt dropped after a transport failure: %d pending", len(pending))
	}
	if err := w.Replay(ctx); err != nil {
		t.Fatalf("replay after recovery: %v", err)
	}
	if pending, _ := j.Pending(ctx); len(pending) != 0 {
		t.Fatalf("receipt still pending after delivery: %d", len(pending))
	}
	if len(l.accepted) != 1 || l.accepted[0] != "a1" {
		t.Fatalf("accepted %v, want [a1]", l.accepted)
	}
}

// One undeliverable attempt keeps its own order but does not hold back the
// receipts of other attempts.
func TestReplayRefusedAttemptDoesNotBlockOthers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	j := &replayJournal{}
	for _, r := range []orch.Receipt{replayReceipt("a1", 1), replayReceipt("a1", 2), replayReceipt("b1", 1)} {
		if err := j.Put(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	l := &replayLink{refuse: map[string]error{"a1": errors.New("connection refused")}}
	w := New(l, Config{Journal: j}, slog.New(slog.DiscardHandler))

	if err := w.Replay(ctx); err == nil {
		t.Fatal("replay with an undelivered attempt reported success")
	}
	if len(l.accepted) != 1 || l.accepted[0] != "b1" {
		t.Fatalf("accepted %v, want [b1]", l.accepted)
	}
	if pending, _ := j.Pending(ctx); len(pending) != 2 {
		t.Fatalf("pending %d, want the two a1 receipts", len(pending))
	}
}

// A stale fence or an unknown attempt is an explicit Orchestrator refusal:
// the receipt is acknowledged and dropped instead of replayed forever.
func TestReplayAcksExplicitOrchestratorRefusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	j := &replayJournal{}
	for _, r := range []orch.Receipt{replayReceipt("stale", 1), replayReceipt("gone", 1)} {
		if err := j.Put(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	l := &replayLink{refuse: map[string]error{"stale": orch.ErrStaleFence, "gone": orch.ErrNotFound}}
	w := New(l, Config{Journal: j}, slog.New(slog.DiscardHandler))

	if err := w.Replay(ctx); err != nil {
		t.Fatalf("explicit refusals must not fail the replay: %v", err)
	}
	if pending, _ := j.Pending(ctx); len(pending) != 0 {
		t.Fatalf("refused receipts still pending: %d", len(pending))
	}
}

// The replay wait doubles after each failure, stays within the ceiling, and
// never drops below the base interval.
func TestNextReplayDelayCapsAtCeiling(t *testing.T) {
	t.Parallel()
	base := time.Second
	cases := []struct {
		current, base, want time.Duration
	}{
		{base, base, 2 * time.Second},
		{2 * time.Second, base, 4 * time.Second},
		{16 * time.Second, base, replayCeiling},
		{replayCeiling, base, replayCeiling},
		{40 * time.Second, 40 * time.Second, 40 * time.Second},
	}
	for _, c := range cases {
		if got := nextReplayDelay(c.current, c.base); got != c.want {
			t.Fatalf("nextReplayDelay(%s, %s) = %s, want %s", c.current, c.base, got, c.want)
		}
	}
}

// traceJournal keeps every receipt the worker writes, so a test reads the trace each one names.
type traceJournal struct {
	*replayJournal
	mu2     sync.Mutex
	written []orch.Receipt
}

func (j *traceJournal) Put(ctx context.Context, r orch.Receipt) error {
	j.mu2.Lock()
	j.written = append(j.written, r)
	j.mu2.Unlock()
	return j.replayJournal.Put(ctx, r)
}

// Every receipt of an attempt names the parent of its envelope; a foreign span in the caller's context and a malformed parent name
// none (IMPL-083 F20).
func TestHandleNamesTheEnvelopeParentOnItsReceipts(t *testing.T) {
	t.Parallel()
	const parent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	const foreign = "00-11111111111111111111111111111111-2222222222222222-01"
	cases := []struct {
		name  string
		ctx   context.Context
		trace string
		want  string
	}{
		{name: "valid parent", ctx: context.Background(), trace: parent, want: parent},
		{name: "malformed parent", ctx: context.Background(), trace: "not a traceparent"},
		{name: "empty parent", ctx: context.Background()},
		{name: "foreign span cleared", ctx: remoteParent(context.Background(), foreign)},
		{name: "foreign span replaced", ctx: remoteParent(context.Background(), foreign), trace: parent, want: parent},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			j := &traceJournal{replayJournal: &replayJournal{}}
			w := New(&replayLink{}, Config{Journal: j}, slog.New(slog.DiscardHandler))
			// The envelope has no principal, so it is refused as no_send before any executor is looked up: that receipt is the attempt's only one.
			w.Handle(c.ctx, ports.Envelope{AttemptID: "a1", Fence: 1, Trace: c.trace})
			j.mu2.Lock()
			written := append([]orch.Receipt(nil), j.written...)
			j.mu2.Unlock()
			if len(written) != 1 || written[0].Kind != orch.ReceiptNoSend || written[0].Trace != c.want {
				t.Fatalf("receipts %+v, want one no_send naming %q", written, c.want)
			}
		})
	}
}
