package hostworker_test

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// TestDrainCancelsAnIdlePoll checks that a poll which received nothing ends with a drain, and that the drain waits for the
// poll to leave before it returns.
func TestDrainCancelsAnIdlePoll(t *testing.T) {
	t.Parallel()
	gate := hostworker.NewGate()
	pollCtx, poll, err := gate.EnterPoll(context.Background(), "turn")
	if err != nil {
		t.Fatal(err)
	}
	drained := make(chan error, 1)
	go func() { drained <- gate.Drain(context.Background(), 10*time.Second) }()
	select {
	case <-pollCtx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the drain did not cancel the idle poll")
	}
	select {
	case err := <-drained:
		t.Fatalf("the drain returned before the poll left: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	poll.Leave()
	if err := <-drained; err != nil {
		t.Fatalf("drain: %v", err)
	}
	if gate.Active() != 0 || !gate.Closed() {
		t.Fatalf("after the drain: active=%d closed=%v", gate.Active(), gate.Closed())
	}
}

// TestAcceptedPollIsProtectedByTheDrain checks that a poll which received work is not cancelled by a drain, and that the drain
// waits for the work to end.
func TestAcceptedPollIsProtectedByTheDrain(t *testing.T) {
	t.Parallel()
	gate := hostworker.NewGate()
	pollCtx, poll, err := gate.EnterPoll(context.Background(), "turn")
	if err != nil {
		t.Fatal(err)
	}
	poll.Accept()
	drained := make(chan error, 1)
	go func() { drained <- gate.Drain(context.Background(), 10*time.Second) }()
	select {
	case <-pollCtx.Done():
		t.Fatal("the drain cancelled a poll that had received work")
	case <-time.After(50 * time.Millisecond):
	}
	select {
	case err := <-drained:
		t.Fatalf("the drain returned while the accepted work ran: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	poll.Leave()
	if err := <-drained; err != nil {
		t.Fatalf("drain: %v", err)
	}
}

// TestClosedGateRefusesPolls checks that a closed barrier admits no poll, and that the gate admits polls again once it opens.
func TestClosedGateRefusesPolls(t *testing.T) {
	t.Parallel()
	gate := hostworker.NewGate()
	if err := gate.Drain(context.Background(), time.Second); err != nil {
		t.Fatalf("drain of an idle gate: %v", err)
	}
	if _, _, err := gate.EnterPoll(context.Background(), "turn"); !errors.Is(err, hostworker.ErrGateClosed) {
		t.Fatalf("poll on a closed gate: %v", err)
	}
	gate.Open()
	_, poll, err := gate.EnterPoll(context.Background(), "turn")
	if err != nil {
		t.Fatalf("poll after open: %v", err)
	}
	poll.Leave()
}

// longPollLink is a host link whose poll waits until its context ends, as an idle worker's long poll does.
type longPollLink struct {
	*pollingLink
	polling chan struct{}
	once    sync.Once
}

func (l *longPollLink) Poll(ctx context.Context) (ports.Envelope, bool, error) {
	l.once.Do(func() { close(l.polling) })
	<-ctx.Done()
	return ports.Envelope{}, false, ctx.Err()
}

// TestIdleLongPollDoesNotHoldASafeMomentBack runs the real worker loop with an idle long poll and a staged release: the safe
// moment drains the gate, the poll ends, and the release switches at once instead of waiting for a gap in the polls.
func TestIdleLongPollDoesNotHoldASafeMomentBack(t *testing.T) {
	t.Parallel()
	link := &longPollLink{pollingLink: &pollingLink{}, polling: make(chan struct{})}
	gate := hostworker.NewGate()
	w := hostworker.New(link, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Backoff: time.Millisecond, Gate: gate,
	}, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := runWorker(ctx, w)
	waitReady(t, w)
	select {
	case <-link.polling:
	case <-time.After(5 * time.Second):
		t.Fatal("the worker never polled")
	}
	var exits []int
	moment := newMoment(safeLayout(t), gate, nil, &exits)
	moment.Drain = 2 * time.Second
	switched := make(chan bool, 1)
	go func() { switched <- check(moment) }()
	select {
	case ok := <-switched:
		if !ok {
			t.Fatal("the safe moment deferred behind an idle poll")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the safe moment waited behind an idle poll")
	}
	if len(exits) != 1 || exits[0] != hostworker.ExitRestart {
		t.Fatalf("exits = %v, want one exit with %d", exits, hostworker.ExitRestart)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run: %v", err)
	}
}

// TestSafeMomentDoesNotSwitchToARequestThatWasReplaced holds the state lock as an updater does, while the safe moment waits
// for it: a newer request is recorded meanwhile. The safe moment must not switch to the release it checked, and the newer
// request is applied by the next check.
func TestSafeMomentDoesNotSwitchToARequestThatWasReplaced(t *testing.T) {
	t.Parallel()
	l := safeLayout(t)
	stageSigned(t, l, 3)
	held, ok, err := l.State().TryLock("lock")
	if err != nil || !ok {
		t.Fatalf("hold the state lock: %v %v", ok, err)
	}
	gate := hostworker.NewGate()
	var exits []int
	moment := newMoment(l, gate, nil, &exits)
	result := make(chan bool, 1)
	go func() { result <- check(moment) }()
	// The drain runs after the request was read: once the gate is closed, the check has seen release 2.
	deadline := time.Now().Add(5 * time.Second)
	for !gate.Closed() {
		if time.Now().After(deadline) {
			t.Fatal("the safe moment never drained")
		}
		time.Sleep(time.Millisecond)
	}
	requestSigned(t, l, 3, false)
	_ = held.Release()
	if <-result {
		t.Fatal("the safe moment switched to a release whose request was replaced")
	}
	if got := currentIs(t, l); got != testLabel+"-1" {
		t.Fatalf("current = %s after the replaced request", got)
	}
	if gate.Closed() {
		t.Fatal("the gate stayed closed after a check that did not switch")
	}
	if label, serial, ok, _ := l.State().Request(); !ok || label != testLabel || serial != 3 {
		t.Fatalf("the newer request was lost: %s %d %v", label, serial, ok)
	}
	if !check(moment) {
		t.Fatal("the next check did not apply the newer request")
	}
	if got := currentIs(t, l); got != testLabel+"-3" {
		t.Fatalf("current = %s, want the newer release", got)
	}
}

// TestBusySessionIsNotIdleWithoutAReadableJournal checks the proof of idleness: a session that shows it works is never idle,
// a session at its prompt whose state cannot be read is unknown, and a session whose CLI exited runs no turn.
func TestBusySessionIsNotIdleWithoutAReadableJournal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	live := []orch.LiveWorkSession{{Key: "k"}}
	busy := newSessions(t, &sessionRuntime{live: live, readiness: ports.InputBusy}, nil)
	if idle, known := busy.Idle(ctx); idle || !known {
		t.Fatalf("a busy session without a readable journal: idle=%v known=%v", idle, known)
	}
	prompt := newSessions(t, &sessionRuntime{live: live, readiness: ports.InputReady}, nil)
	if idle, known := prompt.Idle(ctx); idle || known {
		t.Fatalf("a session at its prompt whose journal cannot be read: idle=%v known=%v", idle, known)
	}
	starting := newSessions(t, &sessionRuntime{live: live, readiness: ports.InputStarting}, nil)
	if idle, known := starting.Idle(ctx); idle || !known {
		t.Fatalf("a starting session: idle=%v known=%v", idle, known)
	}
	exited := newSessions(t, &sessionRuntime{live: live, readiness: ports.InputClosed}, nil)
	if idle, known := exited.Idle(ctx); !idle || !known {
		t.Fatalf("a session whose CLI exited: idle=%v known=%v", idle, known)
	}
}
