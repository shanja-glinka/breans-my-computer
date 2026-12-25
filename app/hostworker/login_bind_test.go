package hostworker_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

type verdict struct{ kind string }

func (v verdict) Error() string     { return v.kind }
func (v verdict) Unreadable() bool  { return v.kind == "unreadable" }
func (v verdict) Substituted() bool { return v.kind == "substituted" }
func (v verdict) NoLogin() bool     { return v.kind == "nologin" }

// judged is a substitution with the record version and the file hash it was judged on.
type judged struct {
	verdict
	version, hash string
}

func (j judged) Seen() (version, hash string) { return j.version, j.hash }

// boundLogins is a shared host's login store with the login bind: the checks answer in order.
type boundLogins struct {
	fixedLogins
	mu      sync.Mutex
	answers []error
	checks  int
	cleared []string
	// evidence is what each ClearLogin was asked to clear; declined, when set, answers that the
	// login changed meanwhile.
	evidence [][2]string
	declined bool
	seeded   []seedCall
}

func newBoundLogins(home string, answers ...error) *boundLogins {
	b := &boundLogins{answers: answers}
	b.home, b.version = home, "v1"
	return b
}

type seedCall struct {
	principal, executor, path string
	trusted                   []string
}

func (b *boundLogins) CheckCredential(context.Context, string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.checks++
	if len(b.answers) == 0 {
		return nil
	}
	err := b.answers[0]
	b.answers = b.answers[1:]
	return err
}

func (b *boundLogins) ClearLogin(_ context.Context, principal, version, hash string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.evidence = append(b.evidence, [2]string{version, hash})
	if b.declined {
		return false, nil
	}
	b.cleared = append(b.cleared, principal)
	return true, nil
}

func (b *boundLogins) SeedCLIFolder(_ context.Context, principal, executor, path string, trusted []string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, err := os.Stat(path); err != nil {
		return errors.New("the launcher must have made the CLI folder before the seed")
	}
	b.seeded = append(b.seeded, seedCall{principal, executor, path, trusted})
	return nil
}

type fakeBinding struct {
	mu       sync.Mutex
	folders  []string
	migrated []string
	refuse   map[string]bool
	cleaned  []string
	// cleanErr, when set, is what the launcher answers to cleanup-root (a refusal: the turn is live).
	cleanErr error
}

// CleanupRoot is the launcher's cleanup-root verb: it removes the root, as root can.
func (f *fakeBinding) CleanupRoot(_ context.Context, turn, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleaned = append(f.cleaned, turn+"|"+path)
	if f.cleanErr != nil {
		return f.cleanErr
	}
	return os.RemoveAll(path)
}

func (f *fakeBinding) CLIFolder(_ context.Context, _, path string) error {
	f.mu.Lock()
	f.folders = append(f.folders, path)
	f.mu.Unlock()
	return os.MkdirAll(path, 0o700)
}

func (f *fakeBinding) LoginStoreMigrate(_ context.Context, principal string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.migrated = append(f.migrated, principal)
	if f.refuse[principal] {
		return errors.New("refused")
	}
	return nil
}

// turnCLI records the turn it was given and checks the folders while it runs.
type turnCLI struct {
	inner *cli
	mu    sync.Mutex
	turn  ports.Turn
	seen  bool
	cliOK bool
}

func (c *turnCLI) Probe(ctx context.Context) (ports.Capabilities, error) { return c.inner.Probe(ctx) }

func (c *turnCLI) Run(ctx context.Context, turn ports.Turn, events chan<- ports.TurnEvent) (ports.TurnResult, error) {
	c.mu.Lock()
	c.turn, c.seen = turn, true
	_, err := os.Stat(turn.CLIHome)
	c.cliOK = err == nil
	c.mu.Unlock()
	return c.inner.Run(ctx, turn, events)
}

func boundHost(t *testing.T, logins *boundLogins, binding *fakeBinding, logs *bytes.Buffer) (*hostworker.Worker, *link, *turnCLI, string) {
	t.Helper()
	handler := slog.Handler(slog.DiscardHandler)
	if logs != nil {
		handler = slog.NewTextHandler(logs, nil)
	}
	log := slog.New(handler)
	credentials := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"h-codex": {}}, nil, logins, log).WithLoginBinding(binding).WithVerifyPause(time.Millisecond)
	l := &link{}
	executor := &turnCLI{inner: &cli{l: l, digest: "x"}}
	state := t.TempDir()
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: state, Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": executor}, Backoff: 1,
		Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
		Credentials: credentials, Now: func() time.Time { return time.Unix(0, generation) },
	}, log)
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	return w, l, executor, state
}

// IMPL-059 B2b item 1: a Codex turn on a shared host runs in its session home with a CLI folder
// of its own attempt, made by the launcher and seeded before the run; only the journal of the
// binding is kept; the principal folder is never the turn's home.
func TestCodexTurnRunsInTheSessionHomeWithAnAttemptCLIFolder(t *testing.T) {
	t.Parallel()
	logins, binding := newBoundLogins("/fake/principals/h-codex"), &fakeBinding{}
	w, l, executor, state := boundHost(t, logins, binding, nil)
	w.Handle(context.Background(), envelope())
	executor.mu.Lock()
	defer executor.mu.Unlock()
	turn := executor.turn
	if !executor.seen || turn.LoginBind != "codex" || turn.Principal != "h-codex" || turn.CredentialHome != "" {
		t.Fatalf("turn %+v", turn)
	}
	root := filepath.Join(state, "sessions", "a1")
	if turn.Home != filepath.Join(root, "home") || turn.Journal != filepath.Join(root, "journal") {
		t.Fatalf("home %q journal %q", turn.Home, turn.Journal)
	}
	if want := filepath.Join(root, "attempts") + string(filepath.Separator); !strings.HasPrefix(turn.CLIHome, want) || filepath.Base(turn.CLIHome) != "cli" {
		t.Fatalf("CLI folder %q", turn.CLIHome)
	}
	if !executor.cliOK || len(logins.seeded) != 1 || logins.seeded[0].path != turn.CLIHome || logins.seeded[0].executor != "codex" || !slices.Equal(logins.seeded[0].trusted, []string{turn.Workdir}) {
		t.Fatalf("seed %+v (CLI folder existed during the run: %v)", logins.seeded, executor.cliOK)
	}
	if got := kinds(l); got[len(got)-1] != "receipt:result" {
		t.Fatalf("turn did not reach its result: %v", got)
	}
}

// A session binding keeps its journal and loses the attempt folder after the turn.
func TestTheAttemptCLIFolderIsRemovedAndTheJournalKept(t *testing.T) {
	t.Parallel()
	logins, binding := newBoundLogins(""), &fakeBinding{}
	w, _, executor, _ := boundHost(t, logins, binding, nil)
	env := envelope()
	env.Session = &ports.EnvelopeSession{BindingID: "binding-1"}
	w.Handle(context.Background(), env)
	executor.mu.Lock()
	turn := executor.turn
	executor.mu.Unlock()
	if _, err := os.Stat(filepath.Dir(turn.CLIHome)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the attempt folder must be removed: %v", err)
	}
	for _, name := range []string{"sessions", "codex-state"} {
		if info, err := os.Stat(filepath.Join(turn.Journal, name)); err != nil || !info.IsDir() {
			t.Fatalf("journal %s: %v", name, err)
		}
	}
}

// Item 6: an unreadable or partial file is read again after a pause and is no mismatch.
func TestUnreadableLoginIsRetriedAndIsNotAMismatch(t *testing.T) {
	t.Parallel()
	logins := newBoundLogins("", verdict{"unreadable"}, verdict{"unreadable"})
	w, l, _, _ := boundHost(t, logins, &fakeBinding{}, nil)
	w.Handle(context.Background(), envelope())
	if got := kinds(l); got[len(got)-1] != "receipt:result" || logins.checks != 3 || len(logins.cleared) != 0 {
		t.Fatalf("calls %v checks %d cleared %v", got, logins.checks, logins.cleared)
	}
}

func TestLoginThatStaysUnreadableRefusesTheTurnWithoutClearingTheLogin(t *testing.T) {
	t.Parallel()
	answers := slices.Repeat([]error{verdict{"unreadable"}}, 10)
	logins := newBoundLogins("", answers...)
	w, l, executor, _ := boundHost(t, logins, &fakeBinding{}, nil)
	w.Handle(context.Background(), envelope())
	if got := kinds(l); got[len(got)-1] != "receipt:no_send" || !strings.Contains(string(l.receipts[0].Body), "credential_unreadable") || len(logins.cleared) != 0 || executor.seen {
		t.Fatalf("calls %v cleared %v", got, logins.cleared)
	}
}

// A mismatch seen once is not enough: the second read passes, the turn runs.
func TestAMismatchSeenOnceDoesNotBlockThePrincipal(t *testing.T) {
	t.Parallel()
	logins := newBoundLogins("", verdict{"substituted"})
	w, l, _, _ := boundHost(t, logins, &fakeBinding{}, nil)
	w.Handle(context.Background(), envelope())
	if got := kinds(l); got[len(got)-1] != "receipt:result" || len(logins.cleared) != 0 {
		t.Fatalf("calls %v cleared %v", got, logins.cleared)
	}
}

// A mismatch confirmed twice sets "not signed in", logs the event and refuses the turn.
func TestAMismatchConfirmedTwiceHoldsThePrincipalWithNoLogin(t *testing.T) {
	t.Parallel()
	logins := newBoundLogins("", verdict{"substituted"}, verdict{"substituted"})
	var logs bytes.Buffer
	w, l, executor, _ := boundHost(t, logins, &fakeBinding{}, &logs)
	w.Handle(context.Background(), envelope())
	if got := kinds(l); got[len(got)-1] != "receipt:no_send" || !strings.Contains(string(l.receipts[0].Body), "credential_missing") || executor.seen {
		t.Fatalf("calls %v", got)
	}
	if !slices.Equal(logins.cleared, []string{"h-codex"}) || !strings.Contains(logs.String(), "event="+hostworker.EventLoginSubstituted) {
		t.Fatalf("cleared %v logs %s", logins.cleared, logs.String())
	}
	if strings.Contains(logs.String(), "access_token") {
		t.Fatal("no credential value may be logged")
	}
}

// Item 5: the migration of the stores goes through the gate, skips a held principal and goes on
// after a refusal.
func TestMigrateLoginStoresSkipsAHeldPrincipalAndGoesOnAfterARefusal(t *testing.T) {
	t.Parallel()
	binding := &fakeBinding{refuse: map[string]bool{"b": true}}
	var logs bytes.Buffer
	hostworker.MigrateLoginStores{
		Principals: []string{"a", "b", "c", "held"}, Binding: binding, Gate: gate{"held"}, Log: slog.New(slog.NewTextHandler(&logs, nil)),
	}.Execute(context.Background())
	if !slices.Equal(binding.migrated, []string{"a", "b", "c"}) {
		t.Fatalf("migrated %v", binding.migrated)
	}
	if !strings.Contains(logs.String(), "credential_recovery_hold") || !strings.Contains(logs.String(), "login_store_migrate_refused") {
		t.Fatalf("logs %s", logs.String())
	}
}

type gate struct{ held string }

func (g gate) Gate(_ context.Context, principal string) error {
	if principal == g.held {
		return hostworker.ErrRecoveryHold
	}
	return nil
}

const (
	provenTurn   = "0123456789abcdef0123456789abcdef"
	unprovenTurn = "fedcba9876543210fedcba9876543210"
	probeTurn    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

// L1 and finding 5: the roots that an earlier run left go at startup, each only after its own
// turn is proven stopped, and only through the launcher's cleanup-root verb.
func TestStartupSweepRemovesOnlyTheRootsOfProvenStoppedTurns(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	proven := filepath.Join(state, "sessions", "old", "attempts", provenTurn)
	unproven := filepath.Join(state, "sessions", "old", "attempts", unprovenTurn)
	kept := filepath.Join(state, "sessions", "old", "journal", "sessions")
	// The root of a quota probe goes as well (SESSIONS/probe-<turn>); a name that is no turn stays.
	probe := filepath.Join(state, "sessions", "probe-"+probeTurn)
	stray := filepath.Join(state, "sessions", "old", "attempts", "not-a-turn")
	for _, dir := range []string{filepath.Join(proven, "cli"), filepath.Join(unproven, "cli"), kept, filepath.Join(probe, "home", ".codex"), stray} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	binding := &fakeBinding{}
	var proofs []string
	var logs bytes.Buffer
	hostworker.SweepLoginRoots{
		StateRoot: state, Cleanup: binding.CleanupRoot, Log: slog.New(slog.NewTextHandler(&logs, nil)),
		Prove: func(turn string) error {
			proofs = append(proofs, turn)
			if turn == unprovenTurn {
				return &ports.RecoveryError{Turn: turn}
			}
			return nil
		},
	}.Execute(context.Background())
	for _, gone := range []string{proven, probe} {
		if _, err := os.Stat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s must be removed after its proof: %v", gone, err)
		}
	}
	for _, stays := range []string{unproven, kept, stray} {
		if _, err := os.Stat(stays); err != nil {
			t.Errorf("%s must stay: %v", stays, err)
		}
	}
	if slices.Contains(binding.cleaned, unprovenTurn+"|"+unproven) || len(binding.cleaned) != 2 {
		t.Fatalf("the launcher was asked to remove %v", binding.cleaned)
	}
	if !strings.Contains(logs.String(), "event="+hostworker.EventCLIFoldersNotSwept) || !strings.Contains(logs.String(), "stop_unproven") {
		t.Fatalf("an unproven root must be logged: %s", logs.String())
	}
	if !slices.Contains(proofs, probeTurn) {
		t.Fatalf("proofs %v", proofs)
	}
}

// B2b-2, item F: the Claude layout is swept by the same rule. The CLI folder of a Claude attempt
// (it holds the session copy of the login, .credentials.json) and the root of a Claude probe go
// after their stop is proven, through the launcher's cleanup-root verb; those of an unproven turn
// stay and are logged with the "stop unproven" marker, and the CLI folder of a live work session
// (home/.claude of its own root, outside attempts/) is never taken for a leftover.
func TestStartupSweepCoversClaudeAttemptAndProbeRoots(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	provenAttempt := filepath.Join(state, "sessions", "work", "attempts", provenTurn)
	unprovenAttempt := filepath.Join(state, "sessions", "work", "attempts", unprovenTurn)
	provenProbe := filepath.Join(state, "sessions", "probe-"+probeTurn)
	unprovenProbe := filepath.Join(state, "sessions", "probe-"+unprovenTurn)
	sessionCLI := filepath.Join(state, "sessions", "work", "home", ".claude")
	for _, cli := range []string{filepath.Join(provenAttempt, "cli"), filepath.Join(unprovenAttempt, "cli"), filepath.Join(provenProbe, "home", ".claude"), filepath.Join(unprovenProbe, "home", ".claude"), sessionCLI} {
		if err := os.MkdirAll(cli, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cli, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"copy"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	binding := &fakeBinding{}
	var logs bytes.Buffer
	hostworker.SweepLoginRoots{
		StateRoot: state, Cleanup: binding.CleanupRoot, Log: slog.New(slog.NewTextHandler(&logs, nil)),
		Prove: func(turn string) error {
			if turn == unprovenTurn {
				return &ports.RecoveryError{Turn: turn}
			}
			return nil
		},
	}.Execute(context.Background())
	for _, gone := range []string{provenAttempt, provenProbe} {
		if _, err := os.Stat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s must be removed after its proof: %v", gone, err)
		}
	}
	for _, stays := range []string{unprovenAttempt, unprovenProbe, sessionCLI} {
		if _, err := os.Stat(stays); err != nil {
			t.Errorf("%s must stay: %v", stays, err)
		}
	}
	if len(binding.cleaned) != 2 || slices.Contains(binding.cleaned, unprovenTurn+"|"+unprovenAttempt) || slices.Contains(binding.cleaned, unprovenTurn+"|"+unprovenProbe) {
		t.Fatalf("the launcher was asked to remove %v", binding.cleaned)
	}
	if out := logs.String(); !strings.Contains(out, "event="+hostworker.EventCLIFoldersNotSwept) || !strings.Contains(out, "stop_unproven") || !strings.Contains(out, "count=2") {
		t.Fatalf("the two unproven roots must be logged with the marker: %s", out)
	}
}

// A proven root that the launcher refuses to remove (the turn is live after all) stays and is logged.
func TestStartupSweepKeepsARootTheLauncherRefuses(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	root := filepath.Join(state, "sessions", "old", "attempts", provenTurn, "cli")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	hostworker.SweepLoginRoots{
		StateRoot: state, Prove: func(string) error { return nil }, Cleanup: (&fakeBinding{cleanErr: errors.New("refused (exit 126)")}).CleanupRoot,
		Log: slog.New(slog.NewTextHandler(&logs, nil)),
	}.Execute(context.Background())
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("a refused root must stay: %v", err)
	}
	if !strings.Contains(logs.String(), "remove_failed") {
		t.Fatalf("logs %s", logs.String())
	}
	// Without a proof call nothing is removed at all.
	hostworker.SweepLoginRoots{StateRoot: state, Cleanup: (&fakeBinding{}).CleanupRoot, Log: slog.New(slog.DiscardHandler)}.Execute(context.Background())
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("no proof, no removal: %v", err)
	}
}

// Finding 5: the worker's own start no longer sweeps; a leftover root is the startup stage's.
func TestWorkerRunLeavesLeftoverRootsToTheStartupStage(t *testing.T) {
	t.Parallel()
	w, _, _, state := boundHost(t, newBoundLogins(""), &fakeBinding{}, nil)
	left := filepath.Join(state, "sessions", "old", "attempts", provenTurn, "cli")
	if err := os.MkdirAll(left, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = w.Run(ctx)
	if _, err := os.Stat(left); err != nil {
		t.Fatalf("Worker.Run must not delete roots that were not proven stopped: %v", err)
	}
}

// Finding 5: the end of a turn is not proven, so its attempt root is left for the sweep.
func TestAnUnprovenTurnKeepsItsAttemptRoot(t *testing.T) {
	t.Parallel()
	for name, session := range map[string]*ports.EnvelopeSession{"with a binding": {BindingID: "binding-1"}, "without a binding": nil} {
		logins, binding := newBoundLogins(""), &fakeBinding{}
		w, _, executor, _ := boundHost(t, logins, binding, nil)
		executor.inner.err = &ports.RecoveryError{Turn: "x"}
		env := envelope()
		env.Session = session
		w.Handle(context.Background(), env)
		executor.mu.Lock()
		turn := executor.turn
		executor.mu.Unlock()
		if len(binding.cleaned) != 0 {
			t.Errorf("%s: the launcher was asked to remove %v", name, binding.cleaned)
		}
		if _, err := os.Stat(filepath.Dir(turn.CLIHome)); err != nil {
			t.Errorf("%s: the attempt root of an unproven turn must stay: %v", name, err)
		}
	}
}

// Finding 9: a proven turn's attempt root goes through the launcher with the unit id of the
// attempt, and a refusal is logged, not lost.
func TestTheAttemptRootIsRemovedThroughTheLauncher(t *testing.T) {
	t.Parallel()
	logins, binding := newBoundLogins(""), &fakeBinding{}
	w, _, executor, state := boundHost(t, logins, binding, nil)
	w.Handle(context.Background(), envelope())
	executor.mu.Lock()
	turn := executor.turn
	executor.mu.Unlock()
	root := filepath.Dir(turn.CLIHome)
	if want := filepath.Base(root) + "|" + root; len(binding.cleaned) != 1 || binding.cleaned[0] != want || filepath.Dir(filepath.Dir(root)) != filepath.Join(state, "sessions", "a1") {
		t.Fatalf("cleaned %v", binding.cleaned)
	}
	var logs bytes.Buffer
	refusing := &fakeBinding{cleanErr: errors.New("refused (exit 126)")}
	w, _, _, _ = boundHost(t, newBoundLogins(""), refusing, &logs)
	w.Handle(context.Background(), envelope())
	if !strings.Contains(logs.String(), "event="+hostworker.EventAttemptRootNotRemoved) || len(refusing.cleaned) != 1 {
		t.Fatalf("a refusal must be logged: %s", logs.String())
	}
}

// Finding 2: a principal cleared between the admission of a turn and its launch refuses the launch.
func TestAPrincipalWithoutALoginRefusesTheLaunch(t *testing.T) {
	t.Parallel()
	logins := newBoundLogins("", verdict{"nologin"})
	w, l, executor, _ := boundHost(t, logins, &fakeBinding{}, nil)
	w.Handle(context.Background(), envelope())
	if got := kinds(l); got[len(got)-1] != "receipt:no_send" || !strings.Contains(string(l.receipts[0].Body), "credential_missing") || executor.seen || len(logins.cleared) != 0 {
		t.Fatalf("calls %v", got)
	}
}

// Finding 6: the clear names the record and file that were judged; a login activated since is
// declined, and the turn judges the new file again.
func TestAClearThatTheStoreDeclinesJudgesTheNewLoginAgain(t *testing.T) {
	t.Parallel()
	seen := judged{verdict{"substituted"}, "login-1", "hash-1"}
	logins := newBoundLogins("", seen, seen, nil)
	logins.declined = true
	w, l, _, _ := boundHost(t, logins, &fakeBinding{}, nil)
	w.Handle(context.Background(), envelope())
	if got := kinds(l); got[len(got)-1] != "receipt:result" || len(logins.cleared) != 0 || !slices.Equal(logins.evidence, [][2]string{{"login-1", "hash-1"}}) {
		t.Fatalf("calls %v cleared %v evidence %v", got, logins.cleared, logins.evidence)
	}
}

// Two mismatches only confirm each other on the same record and file.
func TestMismatchesOnDifferentFilesDoNotConfirmEachOther(t *testing.T) {
	t.Parallel()
	logins := newBoundLogins("", judged{verdict{"substituted"}, "login-1", "hash-1"}, judged{verdict{"substituted"}, "login-1", "hash-2"}, judged{verdict{"substituted"}, "login-1", "hash-2"})
	w, l, _, _ := boundHost(t, logins, &fakeBinding{}, nil)
	w.Handle(context.Background(), envelope())
	if got := kinds(l); got[len(got)-1] != "receipt:no_send" || !slices.Equal(logins.evidence, [][2]string{{"login-1", "hash-2"}}) {
		t.Fatalf("calls %v evidence %v", got, logins.evidence)
	}
}

type fakeAccounts struct {
	mu    sync.Mutex
	calls []string
	err   map[string]error
}

func (f *fakeAccounts) EstablishAccount(_ context.Context, principal string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, principal)
	return f.err[principal] == nil, f.err[principal]
}

// Finding 4: the account is established right after a folder moved to the v3 layout, and only then.
func TestMigrateLoginStoresEstablishesTheAccountOfAMovedFolder(t *testing.T) {
	t.Parallel()
	binding := &fakeBinding{refuse: map[string]bool{"b": true}}
	accounts := &fakeAccounts{err: map[string]error{"c": errors.New("unreadable")}}
	var logs bytes.Buffer
	hostworker.MigrateLoginStores{
		Principals: []string{"a", "b", "c", "held"}, Binding: binding, Accounts: accounts, Gate: gate{"held"}, Log: slog.New(slog.NewTextHandler(&logs, nil)),
	}.Execute(context.Background())
	if !slices.Equal(accounts.calls, []string{"a", "c"}) {
		t.Fatalf("accounts established for %v; a refused or held principal must not get one", accounts.calls)
	}
	if !strings.Contains(logs.String(), "login_account_unreadable") {
		t.Fatalf("logs %s", logs.String())
	}
}
