package hostworker_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// scopeClock is a clock that moves one minute with every wait of the watch, so a test runs without sleeping.
type scopeClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *scopeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	// A second passes with every look at the clock, so two readings are never in the same instant.
	c.at = c.at.Add(time.Second)
	return c.at
}

func (c *scopeClock) after(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
	out := make(chan time.Time, 1)
	out <- c.at
	return out
}

// scopeScript answers the readings in order; once they are used up the next reading stops the watch through stop, so a test
// never runs the watch beyond its script (the fake clock would pass any ceiling).
type scopeScript struct {
	mu    sync.Mutex
	steps []scopeStep
	reads int
	stop  func()
}

type scopeStep struct {
	set   []string
	state string
	err   error
}

func (s *scopeScript) read(context.Context) (hostworker.ScopeReading, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reads >= len(s.steps) {
		s.stop()
		return hostworker.ScopeReading{}, context.Canceled
	}
	step := s.steps[s.reads]
	s.reads++
	if step.err != nil {
		return hostworker.ScopeReading{}, step.err
	}
	state := step.state
	if state == "" {
		state = hostworker.ScopeState
	}
	return hostworker.ScopeReading{Executors: step.set, State: state}, nil
}

// runWatch runs the watch on the script until it finishes or the script is used up, and returns the restart codes asked.
func runWatch(t *testing.T, w hostworker.ScopeWatch, script *scopeScript) []int {
	t.Helper()
	clock := &scopeClock{at: time.Unix(1_700_000_000, 0)}
	var mu sync.Mutex
	var codes []int
	finished := make(chan struct{})
	w.Read, w.Now, w.After = script.read, clock.now, clock.after
	w.Finish = func(code int) {
		mu.Lock()
		codes = append(codes, code)
		mu.Unlock()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	script.stop = cancel
	go func() {
		w.Run(ctx)
		close(finished)
	}()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the watch did not end")
	}
	mu.Lock()
	defer mu.Unlock()
	return append([]int(nil), codes...)
}

// scopeMemory is an in-memory [hostworker.ScopeAttempts].
type scopeMemory struct {
	mu      sync.Mutex
	target  string
	count   int
	cleared int
	// failRecord makes every Record fail, as a state directory that cannot be written does; records counts the calls.
	failRecord bool
	records    int
}

func (m *scopeMemory) Count(target []string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.target == strings.Join(target, ",") {
		return m.count
	}
	return 0
}

func (m *scopeMemory) Record(target []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records++
	if m.failRecord {
		return errors.New("state directory is read-only")
	}
	key := strings.Join(target, ",")
	if m.target != key {
		m.target, m.count = key, 0
	}
	m.count++
	return nil
}

func (m *scopeMemory) Clear() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.target, m.count = "", 0
	m.cleared++
}

func newScript(steps ...scopeStep) *scopeScript {
	return &scopeScript{steps: steps}
}

func TestScopeWatchRestartsWhenTheSetChanges(t *testing.T) {
	script := newScript(scopeStep{set: []string{"codex"}}, scopeStep{set: []string{"codex"}}, scopeStep{set: []string{"codex", "claude"}})
	codes := runWatch(t, hostworker.ScopeWatch{Gate: hostworker.NewGate()}, script)
	if len(codes) != 1 || codes[0] != hostworker.ExitRestart {
		t.Fatalf("restart codes = %v, want [%d]", codes, hostworker.ExitRestart)
	}
}

func TestScopeWatchRestartsWhenAProviderIsRemovedOrTheSetBecomesEmpty(t *testing.T) {
	for name, next := range map[string][]string{"removed": {"codex"}, "empty": nil} {
		t.Run(name, func(t *testing.T) {
			script := newScript(scopeStep{set: []string{"codex", "claude"}}, scopeStep{set: next})
			if codes := runWatch(t, hostworker.ScopeWatch{Gate: hostworker.NewGate()}, script); len(codes) != 1 {
				t.Fatalf("restart codes = %v, want one", codes)
			}
		})
	}
}

func TestScopeWatchIgnoresTheOrderAndUnreadableOrInactiveAnswers(t *testing.T) {
	script := newScript(
		scopeStep{set: []string{"codex", "claude"}},
		scopeStep{set: []string{"claude", "codex"}},
		scopeStep{err: errors.New("offline")},
		scopeStep{set: nil, state: "revoked"},
		scopeStep{set: nil, state: "disconnected"},
		scopeStep{set: []string{"codex", "claude"}},
	)
	if codes := runWatch(t, hostworker.ScopeWatch{Gate: hostworker.NewGate()}, script); len(codes) != 0 {
		t.Fatalf("restart codes = %v, want none", codes)
	}
}

func TestScopeWatchWaitsForAcceptedWork(t *testing.T) {
	gate := hostworker.NewGate()
	ticket, err := gate.Enter("turn")
	if err != nil {
		t.Fatal(err)
	}
	script := newScript(scopeStep{set: []string{"codex"}}, scopeStep{set: []string{"claude"}}, scopeStep{set: []string{"claude"}}, scopeStep{set: []string{"claude"}})
	if codes := runWatch(t, hostworker.ScopeWatch{Gate: gate}, script); len(codes) != 0 {
		t.Fatalf("a turn was interrupted: restart codes = %v", codes)
	}
	if gate.Closed() {
		t.Fatal("the gate stayed closed while a turn ran")
	}
	ticket.Leave()
	script = newScript(scopeStep{set: []string{"codex"}}, scopeStep{set: []string{"claude"}})
	if codes := runWatch(t, hostworker.ScopeWatch{Gate: gate}, script); len(codes) != 1 {
		t.Fatalf("restart codes = %v, want one after the turn ended", codes)
	}
}

func TestScopeWatchLiveSessionsHoldTheRestartUntilTheCeiling(t *testing.T) {
	sessions := fakeSessions{n: 1, known: true, idle: true, idleKnown: true}
	// Each wait moves the clock one minute: two readings stay inside a ten-minute ceiling.
	held := newScript(scopeStep{set: []string{"codex"}}, scopeStep{set: []string{"claude"}}, scopeStep{set: []string{"claude"}})
	if codes := runWatch(t, hostworker.ScopeWatch{Gate: hostworker.NewGate(), Sessions: sessions, Ceiling: 10 * time.Minute}, held); len(codes) != 0 {
		t.Fatalf("live sessions did not hold the restart: %v", codes)
	}
	// Past the ceiling an idle session no longer holds it.
	steps := []scopeStep{{set: []string{"codex"}}}
	for range 12 {
		steps = append(steps, scopeStep{set: []string{"claude"}})
	}
	released := newScript(steps...)
	if codes := runWatch(t, hostworker.ScopeWatch{Gate: hostworker.NewGate(), Sessions: sessions, Ceiling: 3 * time.Minute}, released); len(codes) != 1 {
		t.Fatalf("restart codes = %v, want one past the ceiling", codes)
	}
	// A session that is not idle holds it past the ceiling too.
	busy := fakeSessions{n: 1, known: true, idle: false, idleKnown: true}
	if codes := runWatch(t, hostworker.ScopeWatch{Gate: hostworker.NewGate(), Sessions: busy, Ceiling: 3 * time.Minute}, newScript(steps...)); len(codes) != 0 {
		t.Fatalf("a busy session was cut off: %v", codes)
	}
}

func TestScopeWatchWakeReadsAgainBeforeTheInterval(t *testing.T) {
	wake := make(chan struct{}, 1)
	wake <- struct{}{}
	clock := &scopeClock{at: time.Unix(1_700_000_000, 0)}
	script := newScript(scopeStep{set: []string{"codex"}}, scopeStep{set: []string{"claude"}})
	script.stop = func() {}
	var restarts int
	var mu sync.Mutex
	ctx := t.Context()
	done := make(chan struct{})
	go func() {
		hostworker.ScopeWatch{
			Read: script.read, Gate: hostworker.NewGate(), Wake: wake, Interval: time.Hour, MinGap: time.Millisecond, Now: clock.now,
			// The interval never fires: only the wake can bring the second reading.
			After:  func(time.Duration) <-chan time.Time { return make(chan time.Time) },
			Finish: func(int) { mu.Lock(); restarts++; mu.Unlock() },
		}.Run(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a wake did not bring a reading")
	}
	mu.Lock()
	defer mu.Unlock()
	if restarts != 1 {
		t.Fatalf("restarts = %d, want 1", restarts)
	}
}

func TestScopeWatchSeededWithTheRunningSetCatchesAFirstReadingThatDiffers(t *testing.T) {
	// The launcher fell back to its cached set {codex}; the very first reading says {claude}: a watch that took the first reading
	// as the running set would never restart.
	script := newScript(scopeStep{set: []string{"claude"}})
	w := hostworker.ScopeWatch{Gate: hostworker.NewGate(), Baseline: []string{"codex"}, Seeded: true}
	if codes := runWatch(t, w, script); len(codes) != 1 {
		t.Fatalf("restart codes = %v, want one", codes)
	}
	// An empty running set (a computer with its program alone) is a seed too.
	script = newScript(scopeStep{set: []string{"codex"}})
	w = hostworker.ScopeWatch{Gate: hostworker.NewGate(), Baseline: []string{}, Seeded: true}
	if codes := runWatch(t, w, script); len(codes) != 1 {
		t.Fatalf("restart codes = %v, want one from the empty seed", codes)
	}
	// The same set is no restart.
	script = newScript(scopeStep{set: []string{"claude", "codex"}}, scopeStep{set: []string{"claude", "codex"}})
	w = hostworker.ScopeWatch{Gate: hostworker.NewGate(), Baseline: []string{"codex", "claude"}, Seeded: true}
	if codes := runWatch(t, w, script); len(codes) != 0 {
		t.Fatalf("restart codes = %v, want none", codes)
	}
}

func TestScopeWatchBoundsTheRestartsAskedForOneTarget(t *testing.T) {
	attempts := &scopeMemory{}
	run := func() []int {
		script := newScript(scopeStep{set: []string{"claude"}}, scopeStep{set: []string{"claude"}})
		return runWatch(t, hostworker.ScopeWatch{Gate: hostworker.NewGate(), Baseline: []string{"codex"}, Seeded: true, Attempts: attempts, MaxAttempts: 2}, script)
	}
	// Each run is one start of the program: it restarts twice for the target, and the third start stays.
	for range 2 {
		if codes := run(); len(codes) != 1 {
			t.Fatalf("restart codes = %v, want one", codes)
		}
	}
	if codes := run(); len(codes) != 0 {
		t.Fatalf("a restart was asked for past the bound: %v", codes)
	}
	// A new target is a new count, and the running set reaching the approved one clears the record.
	script := newScript(scopeStep{set: []string{"codex", "claude"}})
	if codes := runWatch(t, hostworker.ScopeWatch{Gate: hostworker.NewGate(), Baseline: []string{"codex"}, Seeded: true, Attempts: attempts, MaxAttempts: 2}, script); len(codes) != 1 {
		t.Fatalf("a new target was not tried: %v", codes)
	}
	script = newScript(scopeStep{set: []string{"codex"}})
	runWatch(t, hostworker.ScopeWatch{Gate: hostworker.NewGate(), Baseline: []string{"codex"}, Seeded: true, Attempts: attempts}, script)
	if attempts.cleared == 0 {
		t.Fatal("the record of attempts stayed after the running set became the approved one")
	}
}

func TestScopeWatchKeepsAWakeThatCameInsideTheGap(t *testing.T) {
	wake := make(chan struct{}, 1)
	wake <- struct{}{}
	clock := &scopeClock{at: time.Unix(1_700_000_000, 0)}
	script := newScript(scopeStep{set: []string{"codex"}}, scopeStep{set: []string{"claude"}})
	script.stop = func() {}
	var restarts int
	var mu sync.Mutex
	done := make(chan struct{})
	go func() {
		hostworker.ScopeWatch{
			Read: script.read, Gate: hostworker.NewGate(), Wake: wake, Interval: time.Hour, MinGap: 30 * time.Second, Now: clock.now,
			// Only the wait the watch keeps for the wake fires; the interval never does.
			After: func(d time.Duration) <-chan time.Time {
				if d >= time.Hour {
					return make(chan time.Time)
				}
				return clock.after(d)
			},
			Finish: func(int) { mu.Lock(); restarts++; mu.Unlock() },
		}.Run(t.Context())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a wake inside the gap was dropped")
	}
	mu.Lock()
	defer mu.Unlock()
	if restarts != 1 {
		t.Fatalf("restarts = %d, want 1", restarts)
	}
}

func TestScopeWatchNeverOpensAGateAnotherRestartPathDrained(t *testing.T) {
	gate := hostworker.NewGate()
	// The release path holds the claim and has drained the gate for its exit.
	if !gate.Claim() {
		t.Fatal("the claim was refused on a free gate")
	}
	if err := gate.Drain(t.Context(), time.Second); err != nil {
		t.Fatal(err)
	}
	script := newScript(scopeStep{set: []string{"codex"}}, scopeStep{set: []string{"claude"}}, scopeStep{set: []string{"claude"}})
	if codes := runWatch(t, hostworker.ScopeWatch{Gate: gate, Baseline: []string{"codex"}, Seeded: true}, script); len(codes) != 0 {
		t.Fatalf("the watch asked for a restart while another path held the gate: %v", codes)
	}
	if !gate.Closed() {
		t.Fatal("the watch opened a gate that another path had drained")
	}
}

func TestScopeWatchDoesNotRestartWhenTheAttemptCannotBeKept(t *testing.T) {
	// Without a durable count the bound could not hold across restarts: the worker must keep running, the gate open and
	// unsealed, and the target must not be tried again on every reading.
	attempts := &scopeMemory{failRecord: true}
	gate := hostworker.NewGate()
	script := newScript(scopeStep{set: []string{"claude"}}, scopeStep{set: []string{"claude"}}, scopeStep{set: []string{"claude"}})
	if codes := runWatch(t, hostworker.ScopeWatch{Gate: gate, Baseline: []string{"codex"}, Seeded: true, Attempts: attempts}, script); len(codes) != 0 {
		t.Fatalf("a restart was asked for with no attempt kept: %v", codes)
	}
	if gate.Closed() {
		t.Fatal("the gate stayed closed after a restart that was not made")
	}
	if !gate.Claim() {
		t.Fatal("the claim of the gate was not given back")
	}
	if attempts.records != 1 {
		t.Fatalf("record calls = %d, want 1: the blocked target was tried again", attempts.records)
	}
}
