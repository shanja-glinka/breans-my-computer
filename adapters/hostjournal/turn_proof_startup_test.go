package hostjournal_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostjournal"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// holds records the principals put under a recovery hold and the turns they owe.
type holds struct {
	mu    sync.Mutex
	owed  map[string][]string
	calls int
}

func (h *holds) Unproven(_ context.Context, principal string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.owed == nil {
		h.owed = map[string][]string{}
	}
	h.calls++
	h.owed[principal] = append(h.owed[principal], ports.UnprovenTurns(err)...)
}

// launcher stands for the root launcher's stop and completion proof: live units are killed,
// dead ones are answered as absent, and a unit in refuse is not proven.
type launcher struct {
	mu     sync.Mutex
	live   map[string]bool
	refuse map[string]error
	killed []string
	asked  []string
}

func (l *launcher) Stop(turn string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.asked = append(l.asked, turn)
	if err := l.refuse[turn]; err != nil {
		return err
	}
	if l.live[turn] {
		l.killed = append(l.killed, turn)
		delete(l.live, turn)
	}
	return nil
}

func (l *launcher) askedTurns() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.asked)
}

func newProof(j *hostjournal.Journal, l *launcher, h *holds) *hostworker.TurnProof {
	return &hostworker.TurnProof{Journal: j, Stop: l.Stop, Hold: h, Log: slog.New(slog.DiscardHandler), Interval: 5 * time.Millisecond}
}

func mustProve(t *testing.T, p *hostworker.TurnProof) {
	t.Helper()
	if err := p.Prove(context.Background()); err != nil {
		t.Fatalf("startup proof: %v", err)
	}
}

// unlistedOnce is a journal whose first listing of the provable turns fails.
type unlistedOnce struct {
	*hostjournal.Journal
	failed bool
}

func (u *unlistedOnce) ProvableTurns(ctx context.Context) ([]ports.ProvableTurn, error) {
	if !u.failed {
		u.failed = true
		return nil, errors.New("journal directory unreadable")
	}
	return u.Journal.ProvableTurns(ctx)
}

// IMPL-059 B7 fail closed: a startup listing that fails is an error of the startup proof (the
// stage refuses the start). If the process went on anyway, a stop that is refused after a
// successful Recover still holds the principal: the repeated proof holds, once, whatever the
// startup pass saw.
func TestListingErrorThenRecoverThenFailedStopStillHoldsThePrincipal(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root := t.TempDir()
	j := openJournal(t, root)
	started(t, j, "stuck", 4)
	if err := j.MarkTurn(ctx, "stuck", 4, "host-claude"); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j = openJournal(t, root)
	t.Cleanup(func() { _ = j.Close() })
	turn := orch.LauncherTurn("stuck", 4)
	l := &launcher{refuse: map[string]error{turn: &ports.RecoveryError{Turn: turn}}}
	h := &holds{}
	proof := newProof(j, l, h)
	proof.Journal = &unlistedOnce{Journal: j}
	if err := proof.Prove(ctx); err == nil {
		t.Fatal("a startup listing that fails must be an error of the startup proof")
	}
	if err := j.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { proof.Repeat(ctx); close(done) }()
	deadline := time.After(5 * time.Second)
	for {
		h.mu.Lock()
		owed := slices.Clone(h.owed["host-claude"])
		h.mu.Unlock()
		if slices.Equal(owed, []string{turn}) {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("the principal was not held: %v", owed)
		case <-time.After(5 * time.Millisecond):
		}
	}
	time.Sleep(30 * time.Millisecond) // several more passes: the hold is written once
	cancel()
	<-done
	if h.calls != 1 {
		t.Fatalf("holds %d, want 1", h.calls)
	}
	if got := receiptsOf(t, j, "stuck"); !slices.Equal(got, []string{"error/dispatch_interrupted"}) {
		t.Fatalf("receipts %v", got)
	}
}

func receiptsOf(t *testing.T, j *hostjournal.Journal, attempt string) []string {
	t.Helper()
	pending, err := j.Pending(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range pending {
		if r.AttemptID != attempt {
			continue
		}
		code := "-"
		for _, c := range []string{"dispatch_interrupted", "process_gone"} {
			if strings.Contains(string(r.Body), c) {
				code = c
			}
		}
		out = append(out, string(r.Kind)+"/"+code)
	}
	return out
}

// IMPL-059 B7, startup order: the proof runs before Recover. A live unit is killed and
// proven, a dead one is answered as absent; both end as process_gone instead of a bare
// dispatch_interrupted, and neither holds the principal.
func TestStartupProvesLiveAndDeadUnitsBeforeRecover(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	j := openJournal(t, root)
	for _, id := range []string{"live", "dead"} {
		started(t, j, id, 1)
		if err := j.MarkTurn(ctx, id, 1, "host-codex"); err != nil {
			t.Fatal(err)
		}
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j = openJournal(t, root) // the restarted process
	t.Cleanup(func() { _ = j.Close() })
	l := &launcher{live: map[string]bool{orch.LauncherTurn("live", 1): true}}
	h := &holds{}
	mustProve(t, newProof(j, l, h))
	if err := j.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"live", "dead"} {
		if got := receiptsOf(t, j, id); !slices.Equal(got, []string{"error/process_gone"}) {
			t.Fatalf("%s receipts %v, want process_gone alone", id, got)
		}
	}
	if !slices.Equal(l.killed, []string{orch.LauncherTurn("live", 1)}) || h.calls != 0 {
		t.Fatalf("killed %v holds %d; want the live unit killed and nobody held", l.killed, h.calls)
	}
}

// A final receipt in the journal is delivered: the proof is not even asked for. An attempt of the
// old scheme (no mark: an older host, an instrumental task, a lost journal) is not proven; it
// ends as dispatch_interrupted and, with no unit to name, holds nobody.
func TestStartupDoesNotProveAFinalReceiptOrAnOldSchemeAttempt(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	j := openJournal(t, root)
	started(t, j, "delivered", 1)
	if err := j.MarkTurn(ctx, "delivered", 1, "host-codex"); err != nil {
		t.Fatal(err)
	}
	if err := j.Put(ctx, orch.Receipt{AttemptID: "delivered", Fence: 1, Kind: orch.ReceiptResult, Seq: 1, Body: []byte(`{"output":{}}`)}); err != nil {
		t.Fatal(err)
	}
	started(t, j, "old", 2)
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j = openJournal(t, root)
	t.Cleanup(func() { _ = j.Close() })
	l := &launcher{live: map[string]bool{orch.LauncherTurn("delivered", 1): true, orch.LauncherTurn("old", 2): true}}
	h := &holds{}
	mustProve(t, newProof(j, l, h))
	if err := j.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if got := l.askedTurns(); len(got) != 0 || len(l.killed) != 0 {
		t.Fatalf("the launcher was asked about %v (killed %v); neither attempt is provable", got, l.killed)
	}
	if got := receiptsOf(t, j, "delivered"); !slices.Equal(got, []string{"result/-"}) {
		t.Fatalf("delivered receipts %v", got)
	}
	if got := receiptsOf(t, j, "old"); !slices.Equal(got, []string{"error/dispatch_interrupted"}) {
		t.Fatalf("old-scheme receipts %v", got)
	}
	if h.calls != 0 {
		t.Fatalf("holds %d", h.calls)
	}
}

// An unproven stop holds the principal and leaves dispatch_interrupted; the repeated proof then
// adds process_gone behind it, and it holds the principal only once.
func TestUnprovenStopHoldsThePrincipalAndTheRepeatedProofAddsProcessGone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	root := t.TempDir()
	j := openJournal(t, root)
	started(t, j, "stuck", 4)
	if err := j.MarkTurn(ctx, "stuck", 4, "host-claude"); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	j = openJournal(t, root)
	t.Cleanup(func() { _ = j.Close() })
	turn := orch.LauncherTurn("stuck", 4)
	l := &launcher{refuse: map[string]error{turn: &ports.RecoveryError{Turn: turn}}}
	h := &holds{}
	proof := newProof(j, l, h)
	mustProve(t, proof)
	if err := j.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if got := receiptsOf(t, j, "stuck"); !slices.Equal(got, []string{"error/dispatch_interrupted"}) {
		t.Fatalf("receipts %v, want dispatch_interrupted alone while the stop is unproven", got)
	}
	if !slices.Equal(h.owed["host-claude"], []string{turn}) {
		t.Fatalf("holds %v, want host-claude held for %s", h.owed, turn)
	}
	// The launcher gives the proof later; the repeat adds process_gone.
	l.mu.Lock()
	l.refuse = nil
	l.mu.Unlock()
	done := make(chan struct{})
	go func() { proof.Repeat(ctx); close(done) }()
	deadline := time.After(5 * time.Second)
	for {
		if got := receiptsOf(t, j, "stuck"); slices.Equal(got, []string{"error/dispatch_interrupted", "error/process_gone"}) {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("the repeated proof did not add process_gone: %v", receiptsOf(t, j, "stuck"))
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	<-done
	if h.calls != 1 {
		t.Fatalf("the repeated proof held the principal again (%d holds)", h.calls)
	}
}

// A full absence-mark store refuses every proof; that is reported and the record stays pending.
func TestFullAbsenceMarkStoreLeavesTheRecordUnproven(t *testing.T) {
	ctx := context.Background()
	j := openJournal(t, t.TempDir())
	t.Cleanup(func() { _ = j.Close() })
	started(t, j, "a", 1)
	if err := j.MarkTurn(ctx, "a", 1, "host-codex"); err != nil {
		t.Fatal(err)
	}
	turn := orch.LauncherTurn("a", 1)
	l := &launcher{refuse: map[string]error{turn: errors.Join(&ports.RecoveryError{Turn: turn}, ports.ErrProofStoreFull)}}
	h := &holds{}
	mustProve(t, newProof(j, l, h))
	if got, err := j.ProvableTurns(ctx); err != nil || len(got) != 1 {
		t.Fatalf("the record must stay provable: %+v, %v", got, err)
	}
	if h.calls != 1 {
		t.Fatalf("holds %d, want the principal held", h.calls)
	}
}

// capturingCLI hands the turn it was given to the test and, like the launcher-backed process
// runner, calls Assembled before the process would be spawned.
type capturingCLI struct {
	j        *hostjournal.Journal
	turn     ports.Turn
	provable []ports.ProvableTurn
}

func (c *capturingCLI) Probe(context.Context) (ports.Capabilities, error) {
	return ports.Capabilities{Executor: "codex", BinaryDigest: "x"}, nil
}

func (c *capturingCLI) Run(ctx context.Context, turn ports.Turn, _ chan<- ports.TurnEvent) (ports.TurnResult, error) {
	c.turn = turn
	before, _ := c.j.ProvableTurns(ctx)
	if len(before) != 0 {
		return ports.TurnResult{}, errors.New("provable before the command was assembled")
	}
	if turn.Assembled != nil {
		if err := turn.Assembled(); err != nil {
			return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
		}
	}
	c.provable, _ = c.j.ProvableTurns(ctx)
	return ports.TurnResult{Output: []byte(`{}`)}, nil
}

// The model run of an attempt gets the launcher turn derived from it; the journal marks the
// attempt provable (with its principal) only when the run reports its command assembled.
func TestModelRunGetsTheDerivedTurnAndMarksTheJournalWhenAssembled(t *testing.T) {
	ctx := context.Background()
	j := journal(t)
	l := &link{}
	c := &capturingCLI{j: j}
	cfg := hostworker.Config{HostID: "h", StateRoot: t.TempDir(), Journal: j, Executors: map[string]ports.CLIExecutor{"codex": c}, Principals: []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}}, Credentials: credentials{}, Now: func() time.Time { return time.Unix(0, generation) }}
	w := hostworker.New(l, cfg, slog.New(slog.DiscardHandler))
	if err := w.Register(ctx); err != nil {
		t.Fatal(err)
	}
	w.Handle(ctx, envelope())
	want := orch.LauncherTurn("a1", 7)
	if c.turn.LauncherTurn != want || c.turn.Assembled == nil {
		t.Fatalf("turn %q hook %v; want %q and a hook", c.turn.LauncherTurn, c.turn.Assembled != nil, want)
	}
	if len(c.provable) != 1 || c.provable[0] != (ports.ProvableTurn{AttemptID: "a1", Fence: 7, PrincipalID: "h-codex", Turn: want}) {
		t.Fatalf("provable after the mark: %+v", c.provable)
	}
	// The run delivered its result: nothing is left to prove.
	if got, err := j.ProvableTurns(ctx); err != nil || len(got) != 0 {
		t.Fatalf("provable after the result: %+v, %v", got, err)
	}
}
