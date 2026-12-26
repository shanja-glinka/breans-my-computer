package hostworker_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// loginCLI is a fake CLI of one login. It records its name in runs each time it runs a turn, and ends the turn with err when set.
type loginCLI struct {
	name string
	err  error
	// acted makes the turn show a tool result before it ends, as a Claude turn that ran a tool does.
	acted bool
	// during runs inside the turn, before it ends.
	during func()
	mu     *sync.Mutex
	runs   *[]string
}

func (c *loginCLI) Probe(context.Context) (ports.Capabilities, error) {
	return ports.Capabilities{Executor: "codex", BinaryDigest: "digest-" + c.name}, nil
}

func (c *loginCLI) Run(_ context.Context, _ ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	c.mu.Lock()
	*c.runs = append(*c.runs, c.name)
	during := c.during
	c.mu.Unlock()
	if during != nil {
		during()
	}
	events <- ports.TurnEvent{Type: "turn.started"}
	if c.acted {
		events <- ports.TurnEvent{Type: "user"}
	}
	if c.err != nil {
		if c.acted {
			// The adapter reads the whole stream: a turn that showed a tool result carries no proof that nothing ran.
			return ports.TurnResult{}, withoutProof(c.err)
		}
		return ports.TurnResult{}, c.err
	}
	return ports.TurnResult{Output: []byte(`{}`), Usage: &orch.Usage{Scope: orch.UsageTurnDelta, InputTokens: 1, Complete: true}}, nil
}

// routeFixture is a worker of one computer whose codex logins are the default one, run by defaultErr, and a command login codex-work
// that runs its own CLI successfully. The registry is opened under a fresh state root.
type routeFixture struct {
	link *link
	runs []string
	mu   sync.Mutex
	w    *hostworker.Worker
	reg  *hostworker.LoginRegistry
	// root is the state root of the registry file.
	root string
	// actedDefault is the CLI of the default login, and workCLI the CLI of codex-work.
	actedDefault *loginCLI
	workCLI      *loginCLI
}

// refused is a provider refusal the adapter proved came before the turn did anything.
func refused(err error) error { return errors.Join(err, ports.ErrRefusedBeforeWork) }

// withoutProof is err without the adapter's proof that nothing ran.
func withoutProof(err error) error {
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return err
	}
	var kept []error
	for _, e := range joined.Unwrap() {
		if !errors.Is(e, ports.ErrRefusedBeforeWork) {
			kept = append(kept, e)
		}
	}
	return errors.Join(kept...)
}

const routeWorkLogin = "cccccccccccccccccccccccccccccccc"

func newRouteFixture(t *testing.T, defaultErr error, withWorkLogin bool) *routeFixture {
	t.Helper()
	f := &routeFixture{link: &link{}, root: t.TempDir()}
	reg, err := hostworker.OpenLoginRegistry(hostworker.LoginRegistryConfig{Root: f.root, Executors: []string{"codex"}, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	if withWorkLogin {
		err := reg.Update(func(r *providerlogins.Registry) error {
			r.Logins = append(r.Logins, providerlogins.Login{
				ID: routeWorkLogin, Executor: "codex", Kind: providerlogins.KindCommand,
				Label: "codex-work", Generation: 1, Enabled: true,
			})
			r.Revision++
			return nil
		})
		if err != nil {
			t.Fatalf("add codex-work: %v", err)
		}
	}
	f.reg = reg
	defaultCLI := &loginCLI{name: "default", err: defaultErr, mu: &f.mu, runs: &f.runs}
	f.actedDefault = defaultCLI
	workCLI := &loginCLI{name: "codex-work", mu: &f.mu, runs: &f.runs}
	f.workCLI = workCLI
	f.w = hostworker.New(f.link, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": defaultCLI},
		Logins: reg.Routes(), Backoff: time.Millisecond,
		LoginExecutor: func(l providerlogins.Login) (ports.CLIExecutor, bool) {
			if l.ID == routeWorkLogin {
				return workCLI, true
			}
			if l.Kind == providerlogins.KindDefault {
				return defaultCLI, true
			}
			return nil, false
		},
		Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
		Credentials: credentials{}, Now: func() time.Time { return time.Unix(0, generation) },
	}, slog.New(slog.DiscardHandler))
	if err := f.w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	return f
}

// turn handles one attempt of the envelope with the attempt ID and returns the runs so far.
func (f *routeFixture) turn(t *testing.T, attempt string) []string {
	t.Helper()
	env := envelope()
	env.AttemptID, env.Permit.AttemptID = attempt, attempt
	f.w.Handle(context.Background(), env)
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.runs...)
}

// acted makes the default login's turns run a tool before they end.
func (f *routeFixture) acted() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.actedDefault.acted = true
}

// lastReceipt returns the last receipt the link got.
func (f *routeFixture) lastReceipt() orch.Receipt {
	f.link.mu.Lock()
	defer f.link.mu.Unlock()
	if len(f.link.receipts) == 0 {
		return orch.Receipt{}
	}
	return f.link.receipts[len(f.link.receipts)-1]
}

// receiptsOf returns the bodies of the receipts the link got, as text.
func (f *routeFixture) receiptsOf() string {
	f.link.mu.Lock()
	defer f.link.mu.Unlock()
	var b strings.Builder
	for _, r := range f.link.receipts {
		b.Write(r.Body)
	}
	return b.String()
}

// A limit on the default login before the turn did anything hands the same turn to codex-work at once: the refused attempt is a no_send
// with the switch code, which the Orchestrator offers again, and the next attempt runs on codex-work (D-192 item 13).
func TestLimitOnTheDefaultLoginHandsTheTurnToTheOtherLogin(t *testing.T) {
	t.Parallel()
	f := newRouteFixture(t, refused(&ports.ProviderLimitError{ResetAt: time.Unix(0, generation).Add(time.Hour)}), true)
	if runs := f.turn(t, "a1"); len(runs) != 1 || runs[0] != "default" {
		t.Fatalf("first turn ran on %v, want the default login", runs)
	}
	if got := f.lastReceipt(); got.Kind != orch.ReceiptNoSend || !strings.Contains(string(got.Body), "provider_login_switched") {
		t.Fatalf("refused attempt ended with %s %s, want a no_send provider_login_switched", got.Kind, got.Body)
	}
	runs := f.turn(t, "a2")
	if len(runs) != 2 || runs[1] != "codex-work" {
		t.Fatalf("the offered attempt ran on %v, want codex-work", runs)
	}
}

// A switch whose circle cannot be written is not made (IMPL-087 r2 F02): the record of the login the turn left is what keeps the next
// attempt from choosing it again, so without it the turn ends with its own failure, not with the switch no_send.
func TestASwitchWhoseCircleIsNotWrittenEndsWithTheFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into read-only directories")
	}
	t.Parallel()
	f := newRouteFixture(t, refused(&ports.ProviderLimitError{ResetAt: time.Unix(0, generation).Add(time.Hour)}), true)
	f.mu.Lock()
	f.actedDefault.during = func() {
		// The registry file can no longer be written once the turn runs.
		if err := os.Chmod(f.root, 0o500); err != nil {
			t.Error(err)
		}
	}
	f.mu.Unlock()
	t.Cleanup(func() { _ = os.Chmod(f.root, 0o700) })
	f.turn(t, "a1")
	if got := f.lastReceipt(); got.Kind == orch.ReceiptNoSend || !strings.Contains(string(got.Body), "provider_limit") {
		t.Fatalf("a refusal whose circle was not written ended with %s %s, want the provider limit error", got.Kind, got.Body)
	}
	if c := providerlogins.CircleOf(f.reg.Snapshot(), envelope().JobID, "codex"); len(c.Visited) != 0 {
		t.Fatalf("the registry in memory holds a circle the file does not: %+v", c)
	}
}

// A turn that ran a tool before the limit is never offered again: a second run could repeat what it did. It ends with the limit, and
// the next turn goes to codex-work.
func TestLimitAfterAToolKeepsTheTurnAndMovesTheNextOne(t *testing.T) {
	t.Parallel()
	f := newRouteFixture(t, refused(&ports.ProviderLimitError{ResetAt: time.Unix(0, generation).Add(time.Hour)}), true)
	f.acted()
	f.turn(t, "a1")
	if got := f.lastReceipt(); got.Kind != orch.ReceiptError || !strings.Contains(string(got.Body), "provider_limit") {
		t.Fatalf("acted turn ended with %s %s, want the provider limit error", got.Kind, got.Body)
	}
	if runs := f.turn(t, "a2"); len(runs) != 2 || runs[1] != "codex-work" {
		t.Fatalf("next turn ran on %v, want codex-work", runs)
	}
}

// A limit the adapter could not prove came before any work keeps the turn: only positive evidence that nothing ran lets it run again.
func TestLimitWithoutProofKeepsTheTurn(t *testing.T) {
	t.Parallel()
	f := newRouteFixture(t, &ports.ProviderLimitError{ResetAt: time.Unix(0, generation).Add(time.Hour)}, true)
	f.turn(t, "a1")
	if got := f.lastReceipt(); got.Kind != orch.ReceiptError || !strings.Contains(string(got.Body), "provider_limit") {
		t.Fatalf("unproven refusal ended with %s %s, want the provider limit error", got.Kind, got.Body)
	}
}

// The circle never goes back to a login the turn left: when codex-work is limited too, the turn ends with the limit and the reset
// instead of being offered to the default login again (D-192 item 3).
func TestCircleDoesNotGoBackToTheLoginItLeft(t *testing.T) {
	t.Parallel()
	limit := refused(&ports.ProviderLimitError{ResetAt: time.Unix(0, generation).Add(time.Hour)})
	f := newRouteFixture(t, limit, true)
	f.workCLI.err = limit
	f.turn(t, "a1")
	runs := f.turn(t, "a2")
	if len(runs) != 2 || runs[0] != "default" || runs[1] != "codex-work" {
		t.Fatalf("runs = %v, want the default login then codex-work", runs)
	}
	if got := f.lastReceipt(); got.Kind != orch.ReceiptError || !strings.Contains(string(got.Body), "provider_limit") {
		t.Fatalf("closed circle ended with %s %s, want the provider limit error", got.Kind, got.Body)
	}
}

// TestRejectedLoginReachesTheCLIOnTheNextTurn checks that a stored refusal is retried and a successful sign-in restores health.
func TestRejectedLoginReachesTheCLIOnTheNextTurn(t *testing.T) {
	t.Parallel()
	f := newRouteFixture(t, &ports.ProviderFailure{Kind: ports.ErrorKindAuthLost, Err: errors.New("sign-in refused")}, false)
	wantCode := orch.LoginsExhaustedCode(providerlogins.CauseNeedsLogin)
	login := f.reg.Logins("codex")[0]
	for _, id := range []string{"a1", "a2"} {
		f.turn(t, id)
		if got := f.lastReceipt(); got.Kind != orch.ReceiptError || !strings.Contains(string(got.Body), wantCode) {
			t.Fatalf("attempt %s ended with %s %s, want %s", id, got.Kind, got.Body, wantCode)
		}
	}
	if len(f.runs) != 2 || f.reg.Snapshot().Health[login.ID].State != providerlogins.StateNeedsLogin {
		t.Fatalf("rejected sign-in: runs %v, health %+v", f.runs, f.reg.Snapshot().Health[login.ID])
	}

	f.mu.Lock()
	f.actedDefault.err = nil
	f.mu.Unlock()
	if runs := f.turn(t, "a3"); len(runs) != 3 || runs[2] != "default" {
		t.Fatalf("turn after sign-in ran on %v", runs)
	}
	if got := f.lastReceipt(); got.Kind != orch.ReceiptResult {
		t.Fatalf("turn after sign-in ended with %s %s", got.Kind, got.Body)
	}
	if got := f.reg.Snapshot().Health[login.ID]; got.State != providerlogins.StateReady {
		t.Fatalf("successful sign-in left health %+v", got)
	}
}

// A limit with no other login keeps the limit receipt with the reset of the login, so the assistant tells until when.
func TestLimitWithoutAnotherLoginKeepsTheReset(t *testing.T) {
	t.Parallel()
	reset := time.Unix(0, generation).Add(time.Hour)
	f := newRouteFixture(t, &ports.ProviderLimitError{ResetAt: reset}, false)
	f.turn(t, "a1")
	want := "provider_limit:" + reset.UTC().Format(time.RFC3339)
	if got := f.lastReceipt(); got.Kind != orch.ReceiptError || !strings.Contains(string(got.Body), want) {
		t.Fatalf("limit without another login ended with %s %s, want %q", got.Kind, got.Body, want)
	}
}

// A computer with only its default login runs its turns on it, with no trial and no switch.
func TestDefaultOnlyComputerRunsOnItsDefaultLogin(t *testing.T) {
	t.Parallel()
	f := newRouteFixture(t, nil, false)
	if runs := f.turn(t, "a1"); len(runs) != 1 || runs[0] != "default" {
		t.Fatalf("turn ran on %v, want the default login", runs)
	}
	if strings.Contains(f.receiptsOf(), "provider_limit") {
		t.Fatalf("a successful turn sent a limit: %s", f.receiptsOf())
	}
}

// A provider refusal of the sign-in makes the default login need the owner's sign-in, and the next turn goes to codex-work.
func TestAuthLostSwitchesTheNextTurnToTheOtherLogin(t *testing.T) {
	t.Parallel()
	f := newRouteFixture(t, &ports.ProviderFailure{Kind: ports.ErrorKindAuthLost, Err: errors.New("sign-in refused")}, true)
	if runs := f.turn(t, "a1"); len(runs) != 1 {
		t.Fatalf("first turn ran on %v", runs)
	}
	var def providerlogins.Login
	for _, l := range f.reg.Logins("codex") {
		if l.Kind == providerlogins.KindDefault {
			def = l
		}
	}
	if st := f.reg.Snapshot().Health[def.ID].State; st != providerlogins.StateNeedsLogin {
		t.Fatalf("default health = %q, want needs_login", st)
	}
	if runs := f.turn(t, "a2"); len(runs) != 2 || runs[1] != "codex-work" {
		t.Fatalf("second turn ran on %v, want codex-work", runs)
	}
}

// When the next login of the circle refuses the turn too, the circle is closed: the turn ends with the cause the logins wait for, the circle
// is gone from the registry file, and the next turn of the job starts again from the owner's order (IMPL-087 F02, F05).
func TestTheClosedCircleEndsTheTurnWithItsCause(t *testing.T) {
	t.Parallel()
	f := newRouteFixture(t, refused(&ports.ProviderLimitError{ResetAt: time.Unix(0, generation).Add(time.Hour)}), true)
	f.mu.Lock()
	f.workCLI.err = refused(&ports.ProviderFailure{Kind: ports.ErrorKindAuthLost, Err: errors.New("401 unauthorized")})
	f.mu.Unlock()
	f.turn(t, "a1")
	if got := f.lastReceipt(); got.Kind != orch.ReceiptNoSend || !strings.Contains(string(got.Body), orch.CodeLoginSwitched) {
		t.Fatalf("first attempt ended with %s %s, want the switch", got.Kind, got.Body)
	}
	if c := providerlogins.CircleOf(f.reg.Snapshot(), envelope().JobID, "codex"); len(c.Visited) != 1 || c.Reason != providerlogins.ReasonLimit {
		t.Fatalf("circle after the switch = %+v, want the default login left for its limit", c)
	}
	runs := f.turn(t, "a2")
	if len(runs) != 2 || runs[1] != "codex-work" {
		t.Fatalf("the switched attempt ran on %v, want codex-work", runs)
	}
	got := f.lastReceipt()
	if got.Kind != orch.ReceiptError || !strings.Contains(string(got.Body), orch.LoginsExhaustedCode(providerlogins.CauseMixed)) {
		t.Fatalf("the closed circle ended with %s %s, want provider_logins_exhausted:mixed", got.Kind, got.Body)
	}
	if c := providerlogins.CircleOf(f.reg.Snapshot(), envelope().JobID, "codex"); len(c.Visited) != 0 {
		t.Fatalf("the circle stayed after the turn ended: %+v", c)
	}
	if sw := f.reg.Snapshot().LastSwitch["codex"]; sw.Reason != providerlogins.ReasonLimit {
		t.Fatalf("the switch history names %q, want the real failure (limit)", sw.Reason)
	}
}

// The circle of a turn lives in the registry file: a registry opened again, as after a restart of the host, still knows the logins the
// turn left, so the switched attempt never goes back to them (IMPL-087 F02).
func TestTheCircleSurvivesARestartOfTheHost(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	reg, err := hostworker.OpenLoginRegistry(hostworker.LoginRegistryConfig{Root: root, Executors: []string{"codex"}, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	def, _ := reg.Routes().Default("codex")
	if !reg.Routes().Visit("job-1", "codex", def.ID, providerlogins.ReasonTimeout) {
		t.Fatal("the visit was not recorded")
	}
	again, err := hostworker.OpenLoginRegistry(hostworker.LoginRegistryConfig{Root: root, Executors: []string{"codex"}, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	if c := again.Routes().Circle("job-1", "codex"); len(c.Visited) != 1 || c.Visited[0] != def.ID || c.Reason != providerlogins.ReasonTimeout {
		t.Fatalf("circle after a restart = %+v, want the default login left for no answer", c)
	}
	again.Routes().EndCircle("job-1", "codex")
	if c := reg.Routes().Circle("job-1", "codex"); len(c.Visited) != 0 {
		t.Fatalf("the ended circle is still read: %+v", c)
	}
}
