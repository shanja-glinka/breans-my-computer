package hostworker

import (
	"context"
	"log/slog"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// outageLink is a link whose Orchestrator never accepts a receipt. It counts
// receipt attempts and task polls, so a test can tell whether polling ran
// while replay kept failing.
type outageLink struct {
	*replayLink
	receiptAttempts atomic.Int32
	polls           atomic.Int32
}

func (l *outageLink) Receipts(ctx context.Context, attemptID string, rs []orch.Receipt) error {
	l.receiptAttempts.Add(1)
	return l.replayLink.Receipts(ctx, attemptID, rs)
}

func (l *outageLink) Poll(context.Context) (ports.Envelope, bool, error) {
	l.polls.Add(1)
	return ports.Envelope{}, false, nil
}

// A failing startup replay must not block the task poll: polling starts at
// once, while replay retries in its own goroutine with a pause between
// attempts instead of spinning or stopping the worker.
func TestRunPollsWhileReplayRetriesDuringOutage(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 3500*time.Millisecond)
	defer cancel()
	j := &replayJournal{}
	if err := j.Put(ctx, replayReceipt("a1", 1)); err != nil {
		t.Fatal(err)
	}
	link := &outageLink{replayLink: &replayLink{failures: 1 << 30}}
	w := New(link, Config{Journal: j}, slog.New(slog.DiscardHandler))

	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("worker run: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("worker did not stop after its context ended")
	}
	if link.polls.Load() == 0 {
		t.Fatal("task polling never started during the replay outage")
	}
	if n := link.receiptAttempts.Load(); n < 2 {
		t.Fatalf("receipt replay attempts = %d, want at least 2 retries with pauses", n)
	}
	if pending, _ := j.Pending(context.Background()); len(pending) != 1 {
		t.Fatalf("receipt dropped during the outage: %d pending", len(pending))
	}
}

// hangingJournal is a spool whose scan never ends before its context does,
// like a very slow filesystem.
type hangingJournal struct{ *replayJournal }

func (hangingJournal) Pending(ctx context.Context) ([]orch.Receipt, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// A first replay pass that does not end within the startup budget does not
// hold polling back: polling starts once the budget of wall time is spent.
func TestRunPollsWhenTheStartupReplayOutlastsItsBudget(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	link := &outageLink{replayLink: &replayLink{}}
	w := New(link, Config{Journal: hangingJournal{&replayJournal{}}, StartupReplayBudget: 100 * time.Millisecond}, slog.New(slog.DiscardHandler))
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("worker run: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("worker did not stop after its context ended")
	}
	if link.polls.Load() == 0 {
		t.Fatal("task polling waited for an unfinished startup replay")
	}
}

type idleCommandLink struct {
	*replayLink
	replies chan error
	reads   atomic.Int32
}

func (l *idleCommandLink) Register(context.Context, ports.HostRegistration) (result ports.RegistrationResult, lease, pollTimeout time.Duration, err error) {
	return result, lease, time.Second, nil
}

func (l *idleCommandLink) Poll(ctx context.Context) (ports.Envelope, bool, error) {
	select {
	case <-ctx.Done():
		return ports.Envelope{}, false, ctx.Err()
	case err := <-l.replies:
		return ports.Envelope{}, false, err
	}
}

func (l *idleCommandLink) PollCommands(context.Context) ([]ports.HostCommand, error) {
	l.reads.Add(1)
	return nil, nil
}

func TestEmptyLongPollWakesCommandInboxWithoutTerminal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		l := &idleCommandLink{replayLink: &replayLink{}, replies: make(chan error, 1)}
		w := New(l, Config{Commands: CommandRouter{}, Journal: &replayJournal{}}, slog.New(slog.DiscardHandler))
		go func() {
			if err := w.Run(ctx); err != nil {
				t.Error(err)
			}
		}()
		synctest.Wait()
		start := time.Now()
		l.replies <- nil
		synctest.Wait()
		if l.reads.Load() != 1 || !time.Now().Equal(start) {
			t.Fatalf("inbox reads=%d, wait=%v", l.reads.Load(), time.Since(start))
		}
		l.replies <- nil
		synctest.Wait()
		if l.reads.Load() != 1 {
			t.Fatal("duplicate response caused a hot loop")
		}
		time.Sleep(101 * time.Millisecond)
		synctest.Wait()
		if l.reads.Load() != 2 {
			t.Fatalf("lost next response: %d reads", l.reads.Load())
		}
		time.Sleep(time.Second)
		l.replies <- nil
		synctest.Wait()
		if l.reads.Load() != 2 {
			t.Fatal("ordinary idle expiry woke the command inbox")
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if l.reads.Load() != 3 {
			t.Fatal("missing periodic fallback")
		}
	})
}
