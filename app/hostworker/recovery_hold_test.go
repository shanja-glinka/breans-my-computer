package hostworker_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// unit is a launcher turn id.
const unit = "0123456789abcdef0123456789abcdef"

// prover stands for the launcher's completion proof: it answers for each unit and
// counts the calls.
type prover struct {
	mu    sync.Mutex
	ok    bool
	calls []string
}

func (p *prover) prove(turn string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, turn)
	if !p.ok {
		return &ports.RecoveryError{Turn: turn}
	}
	return nil
}

func (p *prover) set(ok bool) {
	p.mu.Lock()
	p.ok = ok
	p.mu.Unlock()
}

// heldWorker is a worker of the shared host over memFolders, whose CLI fails with err.
func heldWorker(t *testing.T, c ports.CLIExecutor, credentials *hostworker.Credentials, l ports.HostLink, observers ...func(context.Context, hostworker.TurnStage)) *hostworker.Worker {
	t.Helper()
	var stage func(context.Context, hostworker.TurnStage)
	if len(observers) != 0 {
		stage = observers[0]
	}
	w := hostworker.New(l, hostworker.Config{
		Stage:  stage,
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": c}, Backoff: time.Millisecond,
		Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
		Credentials: credentials, Now: func() time.Time { return time.Unix(0, generation) },
	}, slog.New(slog.DiscardHandler))
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	return w
}

func receiptCode(t *testing.T, r orch.Receipt) string {
	t.Helper()
	var body struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(r.Body, &body); err != nil {
		t.Fatal(err)
	}
	return body.Code
}

// F4: a turn whose CLI stop is not proven reports its terminal error, and the principal's
// folder is held: the next turn is refused before dispatch (no_send) and never reaches the
// CLI, until the launcher proves every unit; then the hold is lifted and turns run again.
func TestUnprovenStopHoldsTheFolderAndTheNextTurnIsNotDispatched(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	folders := newMemFolders(t, map[string]string{"h-codex": "v1"})
	proof := &prover{}
	credentials := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"h-codex": {}}, nil, folders, slog.New(slog.DiscardHandler)).WithRecovery(proof.prove)
	l := &link{}
	executor := &cli{l: l, digest: "x", err: errors.Join(errors.New("process codex: killed"), &ports.RecoveryError{Turn: unit})}
	w := heldWorker(t, executor, credentials, l)

	w.Handle(ctx, envelope())
	if got := l.receipts[len(l.receipts)-1]; got.Kind != orch.ReceiptError || receiptCode(t, got) != "credential_cleanup_unknown" {
		t.Fatalf("the unproven turn must end in credential_cleanup_unknown: %+v", got)
	}
	if turns, held, _ := folders.Held(ctx, "h-codex"); !held || !slices.Equal(turns, []string{unit}) {
		t.Fatalf("hold = %v %v, want the unproven unit", turns, held)
	}

	second := envelope()
	second.AttemptID, second.Permit.AttemptID = "a2", "a2"
	spawns := strings.Count(strings.Join(kinds(l), " "), "spawn")
	w.Handle(ctx, second)
	got := l.receipts[len(l.receipts)-1]
	if got.AttemptID != "a2" || got.Kind != orch.ReceiptNoSend || receiptCode(t, got) != "credential_recovery_hold" {
		t.Fatalf("a held folder must refuse the next turn before dispatch: %+v", got)
	}
	if n := strings.Count(strings.Join(kinds(l), " "), "spawn"); n != spawns {
		t.Fatalf("a CLI was spawned for a held folder (%d spawns, had %d)", n, spawns)
	}
	if !slices.Contains(proof.calls, unit) {
		t.Fatalf("the refusal must have asked the launcher for the proof again: %v", proof.calls)
	}

	proof.set(true)
	executor.err = nil
	third := envelope()
	third.AttemptID, third.Permit.AttemptID = "a3", "a3"
	w.Handle(ctx, third)
	if got := l.receipts[len(l.receipts)-1]; got.AttemptID != "a3" || got.Kind != orch.ReceiptResult {
		t.Fatalf("after the proof the turn runs: %+v", got)
	}
	if _, held, _ := folders.Held(ctx, "h-codex"); held {
		t.Fatal("the hold must be lifted once every unit is proven")
	}
}

// A hold that names no unit (or a host without the proof call) cannot be proven by
// retrying: it stays until an operator removes it.
func TestHoldWithoutAProvableUnitStaysHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	folders := newMemFolders(t, map[string]string{"h-codex": "v1"})
	credentials := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"h-codex": {}}, nil, folders, slog.New(slog.DiscardHandler)).WithRecovery((&prover{ok: true}).prove)
	credentials.Unproven(ctx, "h-codex", ports.ErrCredentialRecovery)
	if err := credentials.Gate(ctx, "h-codex"); !errors.Is(err, hostworker.ErrRecoveryHold) {
		t.Fatalf("a hold without a unit must stay: %v", err)
	}
	withoutProof := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"h-codex": {}}, nil, folders, slog.New(slog.DiscardHandler))
	if err := withoutProof.Gate(ctx, "h-codex"); !errors.Is(err, hostworker.ErrRecoveryHold) {
		t.Fatalf("a host without the proof call must stay held: %v", err)
	}
	// An error that is not an unproven stop holds nothing.
	credentials.Unproven(ctx, "unknown", errors.New("plain"))
	if err := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"h-codex": {}}, nil, newMemFolders(t, nil), slog.New(slog.DiscardHandler)).Gate(ctx, "h-codex"); err != nil {
		t.Fatalf("a principal that was never held passes: %v", err)
	}
}

// A login whose CLI is not proven stopped reports an unknown outcome and holds the
// folder; while it is held no login and no activation of that principal runs.
func TestUnprovenLoginHoldsTheFolderAndRefusesActivationAndLogin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	folders := newMemFolders(t, map[string]string{"viena-codex": "old"})
	proof := &prover{}
	failing := flow{file: "auth.json", fail: errors.Join(errors.New("killed"), &ports.RecoveryError{Turn: unit}, ports.ErrCredentialRecovery)}
	c := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"viena-codex": {Flow: failing}}, nil, folders, slog.New(slog.DiscardHandler)).WithRecovery(proof.prove)
	updates := &reports{}
	done := startLogin(c, "viena-codex", "s1", updates)
	if !updates.waitFor(ports.CommandAwaitingUser) {
		t.Fatalf("no challenge: %+v", updates.all())
	}
	args, _ := json.Marshal(map[string]string{"sessionId": "s1", "code": "CODE"})
	c.Handle(ctx, ports.HostCommand{ID: "i1", PrincipalID: "viena-codex", Kind: ports.CommandLoginInput, Args: args}, (&reports{}).add)
	<-done
	if last := updates.last(); last.State != ports.CommandOutcomeUnknown || last.Reason != "runtime_cleanup_failed" {
		t.Fatalf("outcome: %+v", last)
	}
	if turns, held, _ := folders.Held(ctx, "viena-codex"); !held || !slices.Equal(turns, []string{unit}) {
		t.Fatalf("hold = %v %v", turns, held)
	}

	activation := &reports{}
	act, _ := json.Marshal(map[string]string{"version": "login-00000000000000000000000000000001"})
	c.Handle(ctx, ports.HostCommand{ID: "a1", PrincipalID: "viena-codex", Kind: ports.CommandCredentialActivate, Args: act}, activation.add)
	if last := activation.last(); last.State != ports.CommandFailed || last.Reason != "credential_recovery_hold" {
		t.Fatalf("a held folder must refuse an activation: %+v", activation.all())
	}
	again := &reports{}
	candidates := folders.liveCandidates()
	<-startLogin(c, "viena-codex", "s2", again)
	if last := again.last(); last.State != ports.CommandFailed || last.Reason != "credential_recovery_hold" {
		t.Fatalf("a held folder must refuse a new login: %+v", again.all())
	}
	if n := folders.liveCandidates(); n != candidates {
		t.Fatalf("a refused login created a candidate: %d, had %d", n, candidates)
	}
}

// quotaCredentials is the quota's view of the credentials, recording the order in which
// the version is read relative to the hold on the folder (F6) and failing the version
// read once the hold was released, as an activation between the two would.
type quotaCredentials struct {
	mu      sync.Mutex
	events  []string
	held    bool
	version string
	gate    error
}

func (q *quotaCredentials) record(e string) {
	q.mu.Lock()
	q.events = append(q.events, e)
	q.mu.Unlock()
}

func (q *quotaCredentials) Version(context.Context, string) (string, error) {
	q.mu.Lock()
	held := q.held
	q.mu.Unlock()
	q.record(fmt.Sprintf("version(held=%t)", held))
	return q.version, nil
}

func (q *quotaCredentials) Home(context.Context, string) (string, error) {
	q.mu.Lock()
	held := q.held
	q.mu.Unlock()
	q.record(fmt.Sprintf("home(held=%t)", held))
	return "/p/" + "folder", nil
}

func (q *quotaCredentials) Share(context.Context, string) (func(), error) {
	q.record("share")
	q.mu.Lock()
	q.held = true
	q.mu.Unlock()
	return func() {
		q.record("release")
		q.mu.Lock()
		q.held = false
		q.mu.Unlock()
	}, nil
}

func (q *quotaCredentials) Gate(context.Context, string) error { return q.gate }

func (q *quotaCredentials) Unproven(_ context.Context, principal string, err error) {
	q.record("unproven:" + principal + ":" + fmt.Sprint(errors.Is(err, ports.ErrCredentialRecovery)))
}

const quotaAnswer = `[{"id":"codex","status":"ok","source":"s","reason":"","windows":[]},{"id":"claude","status":"ok","source":"s","reason":"","windows":[]}]`

// codexCheck is the registered Codex principal of the quota tests.
var codexCheck = hostworker.CheckTarget{ID: "h-codex", Provider: "codex"}

// F6: the version and the folder are read inside the shared hold, so an activation (which
// waits for the hold) cannot fall between the read and the hold.
func TestQuotaReadsTheVersionAndTheFolderInsideTheHold(t *testing.T) {
	t.Parallel()
	credentials := &quotaCredentials{version: "v1"}
	q := hostworker.NewQuota(credentials, func(context.Context, string, string, string) ([]byte, error) {
		credentials.record("probe")
		return []byte(quotaAnswer), nil
	}, slog.New(slog.DiscardHandler))
	q.Read(context.Background(), codexCheck, 0)
	want := []string{"share", "version(held=true)", "home(held=true)", "probe", "release"}
	at := slices.Index(credentials.events, "share")
	if at < 0 || len(credentials.events) < at+len(want) || !slices.Equal(credentials.events[at:at+len(want)], want) {
		t.Fatalf("events %v, want the version and the folder read between share and release: %v", credentials.events, want)
	}
}

// A principal whose version is empty inside the hold (an activation cleared the record
// just before) is reported as having no login and runs no probe; the hold is released.
func TestQuotaReleasesTheHoldWhenThereIsNoLogin(t *testing.T) {
	t.Parallel()
	credentials := &quotaCredentials{}
	probes := 0
	q := hostworker.NewQuota(credentials, func(context.Context, string, string, string) ([]byte, error) {
		probes++
		return nil, errors.New("no probe expected")
	}, slog.New(slog.DiscardHandler))
	reading := q.Read(context.Background(), codexCheck, 0)
	if probes != 0 || reading.Outcome != hostworker.ReadNoLogin {
		t.Fatalf("reading %+v probes %d", reading, probes)
	}
	if credentials.held {
		t.Fatal("the hold must be released when there is no login")
	}
}

// A principal under a recovery hold is not probed.
func TestQuotaSkipsAHeldPrincipal(t *testing.T) {
	t.Parallel()
	credentials := &quotaCredentials{version: "v1", gate: hostworker.ErrRecoveryHold}
	probes := 0
	q := hostworker.NewQuota(credentials, func(context.Context, string, string, string) ([]byte, error) {
		probes++
		return []byte(quotaAnswer), nil
	}, slog.New(slog.DiscardHandler))
	reading := q.Read(context.Background(), codexCheck, 0)
	if probes != 0 || reading.Outcome != hostworker.ReadError || reading.Code != hostworker.CodeFolderFailed {
		t.Fatalf("reading %+v probes %d", reading, probes)
	}
}

// An unproven probe puts the folder under a recovery hold.
func TestQuotaUnprovenProbeHoldsTheFolder(t *testing.T) {
	t.Parallel()
	credentials := &quotaCredentials{version: "v1"}
	q := hostworker.NewQuota(credentials, func(context.Context, string, string, string) ([]byte, error) {
		return nil, &ports.RecoveryError{Turn: unit}
	}, slog.New(slog.DiscardHandler))
	q.Read(context.Background(), codexCheck, 0)
	if !slices.Contains(credentials.events, "unproven:h-codex:true") {
		t.Fatalf("an unproven probe must hold its principal: %v", credentials.events)
	}
}

// waitThenUnproven is a CLI that runs until its turn is ended from outside and whose stop
// then cannot be proven.
type waitThenUnproven struct{ cli }

func (c *waitThenUnproven) Run(ctx context.Context, _ ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	c.l.log("spawn")
	events <- ports.TurnEvent{Type: "turn.started"}
	<-ctx.Done()
	return ports.TurnResult{}, errors.Join(ctx.Err(), &ports.RecoveryError{Turn: unit})
}

// staleMidRunLink answers the first heartbeat and then reports the fence as superseded.
type staleMidRunLink struct{ *link }

func (l *staleMidRunLink) Heartbeat(ctx context.Context, id string, fence int64) (bool, error) {
	l.mu.Lock()
	beats := l.beats
	l.mu.Unlock()
	if beats > 0 {
		l.log("heartbeat")
		return false, orch.ErrStaleFence
	}
	return l.link.Heartbeat(ctx, id, fence)
}

// G2: the unproven stop is recorded whatever the turn result is classified as. A turn that
// is cancelled, or whose fence went stale, and whose CLI stop is then not proven, holds the
// principal exactly like a plain error does.
func TestUnprovenStopHoldsThePrincipalWhateverTheTurnOutcome(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		link func() (ports.HostLink, *link)
		want string
	}{
		"cancelled":   {func() (ports.HostLink, *link) { l := &link{cancelAfter: 1}; return l, l }, "receipt:cancelled"},
		"stale fence": {func() (ports.HostLink, *link) { l := &staleMidRunLink{link: &link{}}; return l, l.link }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			folders := newMemFolders(t, map[string]string{"h-codex": "v1"})
			credentials := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"h-codex": {}}, nil, folders, slog.New(slog.DiscardHandler)).WithRecovery((&prover{}).prove)
			hl, plain := tc.link()
			executor := &waitThenUnproven{}
			executor.l, executor.digest = plain, "x"
			w := heldWorker(t, executor, credentials, hl)
			w.Handle(context.Background(), envelope())
			if tc.want != "" {
				if got := kinds(plain); got[len(got)-1] != tc.want {
					t.Fatalf("the turn must still be reported as %s: %v", tc.want, got)
				}
			}
			if turns, held, _ := folders.Held(context.Background(), "h-codex"); !held || !slices.Equal(turns, []string{unit}) {
				t.Fatalf("hold = %v %v: the unproven stop must be recorded for a %s turn", turns, held, name)
			}
		})
	}
}

// blockedProgressLink holds every progress receipt until release is closed, as a slow Orchestrator would.
type blockedProgressLink struct {
	*link
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (l *blockedProgressLink) Receipts(ctx context.Context, id string, r []orch.Receipt) error {
	if r[0].Kind == orch.ReceiptProgress {
		l.once.Do(func() { close(l.entered) })
		<-l.release
	}
	return l.link.Receipts(ctx, id, r)
}

// H5: the unproven stop is recorded the moment the CLI returns, before the progress forwarder is
// waited for. While the delivery of a progress receipt is blocked the folder is already held, so
// a /usage probe and a next turn are refused.
func TestUnprovenStopHoldsTheFolderBeforeBlockedProgressDeliveryEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	folders := newMemFolders(t, map[string]string{"h-codex": "v1"})
	credentials := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"h-codex": {}}, nil, folders, slog.New(slog.DiscardHandler)).WithRecovery((&prover{}).prove)
	plain := &link{}
	bl := &blockedProgressLink{link: plain, entered: make(chan struct{}), release: make(chan struct{})}
	executor := &cli{l: plain, digest: "x", err: errors.Join(errors.New("process codex: killed"), &ports.RecoveryError{Turn: unit})}
	w := heldWorker(t, executor, credentials, bl)
	done := make(chan struct{})
	go func() { defer close(done); w.Handle(ctx, envelope()) }()
	select {
	case <-bl.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("no progress receipt reached the link")
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if turns, held, _ := folders.Held(ctx, "h-codex"); held && slices.Equal(turns, []string{unit}) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the folder was not held while the progress delivery was still blocked")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-done:
		t.Fatal("the turn ended before its blocked progress delivery was released")
	default:
	}
	if err := credentials.Gate(ctx, "h-codex"); err == nil {
		t.Fatal("a folder held while progress is blocked must refuse the probe and the next turn")
	}
	close(bl.release)
	<-done
}

type observedRecoveryCLI struct {
	*cli
	entered <-chan struct{}
}

func (c observedRecoveryCLI) Run(ctx context.Context, turn ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	if turn.Lifecycle != nil {
		turn.Lifecycle.Started()
		select {
		case <-c.entered:
		case <-ctx.Done():
			return ports.TurnResult{}, ctx.Err()
		}
	}
	return c.cli.Run(ctx, turn, events)
}

func TestUnprovenWorkStopHoldsAndSealsWhileStageSinkIsBlocked(t *testing.T) {
	t.Parallel()
	folders := newMemFolders(t, map[string]string{"h-codex": "v1"})
	credentials := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"h-codex": {}}, nil, folders, slog.New(slog.DiscardHandler)).WithRecovery((&prover{}).prove)
	l := &link{}
	entered := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	executor := observedRecoveryCLI{cli: &cli{l: l, digest: "x", err: &ports.RecoveryError{Turn: unit}}, entered: entered}
	w := heldWorker(t, executor, credentials, l, func(_ context.Context, stage hostworker.TurnStage) {
		if stage.Stage == "started" {
			close(entered)
			<-release
		}
	})
	env := envelope()
	env.Authority.Origin = orch.OriginCoreWork.Scope()
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Handle(t.Context(), env)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the Work process stage never reached the sink")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the blocked stage sink stalled the Work error path")
	}
	turns, held, err := folders.Held(t.Context(), "h-codex")
	if err != nil || !held || !slices.Equal(turns, []string{unit}) {
		t.Fatalf("the unproven Work left no hold: %v, %v, %v", turns, held, err)
	}
	out := l.receipts
	if len(out) == 0 || out[len(out)-1].Kind != orch.ReceiptError || receiptCode(t, out[len(out)-1]) != "credential_cleanup_unknown" {
		t.Fatalf("the error receipt was not sealed: %+v", out)
	}
}
