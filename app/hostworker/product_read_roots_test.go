package hostworker_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// IMPL-059 B2b finding F5 for product-read-v1: every resource of a possibly live turn (the
// product-read root, its work directory, the fetched attachments and the attempt CLI folder) is
// removed only after the turn's end is proven; an unproven end keeps all of them.

// productCLI is a CLI that leaves files in the work directory, in the attachments of its attempt
// and in its CLI folder, then ends with err.
type productCLI struct {
	mu   sync.Mutex
	err  error
	turn ports.Turn
}

func (c *productCLI) Probe(context.Context) (ports.Capabilities, error) {
	return ports.Capabilities{Executor: "codex", BinaryDigest: "x"}, nil
}

func (c *productCLI) Run(_ context.Context, turn ports.Turn, _ chan<- ports.TurnEvent) (ports.TurnResult, error) {
	c.mu.Lock()
	c.turn = turn
	c.mu.Unlock()
	if turn.Assembled != nil {
		// What the launcher's run does before it spawns: the journal learns the unit may exist.
		if err := turn.Assembled(); err != nil {
			return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
		}
	}
	attachments := filepath.Join(turn.Workdir, ".attachments", "a1")
	for path, body := range map[string]string{
		filepath.Join(turn.Workdir, "written"):  "work",
		filepath.Join(attachments, "fetched"):   "attachment",
		filepath.Join(turn.CLIHome, "state.db"): "cli",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return ports.TurnResult{}, err
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			return ports.TurnResult{}, err
		}
	}
	return ports.TurnResult{Output: []byte(`{}`)}, c.err
}

// pendingProofJournal is a journal that lists the attempts whose turn end is still unproven.
type pendingProofJournal struct {
	*memoryJournal
	turns   []ports.ProvableTurn
	listErr error
}

func (*pendingProofJournal) MarkTurn(context.Context, string, int64, string) error { return nil }
func (*pendingProofJournal) TurnGone(context.Context, string, int64) error         { return nil }
func (j *pendingProofJournal) ProvableTurns(context.Context) ([]ports.ProvableTurn, error) {
	return j.turns, j.listErr
}

// productHost is a worker with the login bind (a Codex root: attempts/<turn> CLI folders). stop is
// the launcher's proof of a turn's stop; nil proves nothing.
func productHost(t *testing.T, binding *fakeBinding, executor ports.CLIExecutor, journal ports.ReceiptJournal, state string, logs *bytes.Buffer, stop func(string) error) *hostworker.Worker {
	t.Helper()
	log := testLog(logs)
	credentials := hostworker.NewCredentials(map[string]hostworker.PrincipalHome{"h-codex": {}}, nil, newBoundLogins(""), log).WithLoginBinding(binding).WithVerifyPause(time.Millisecond)
	return productHostWith(t, credentials, executor, journal, state, log, stop)
}

func testLog(logs *bytes.Buffer) *slog.Logger {
	handler := slog.Handler(slog.DiscardHandler)
	if logs != nil {
		handler = slog.NewTextHandler(logs, nil)
	}
	return slog.New(handler)
}

func productHostWith(t *testing.T, creds ports.CredentialStore, executor ports.CLIExecutor, journal ports.ReceiptJournal, state string, log *slog.Logger, stop func(string) error) *hostworker.Worker {
	t.Helper()
	w := hostworker.New(&toolEnabledLink{link: &link{}}, hostworker.Config{
		HostID: "h", StateRoot: state, Journal: journal, ToolServers: toolServerFactoryStub{}, StopProof: stop,
		Executors: map[string]ports.CLIExecutor{"codex": executor}, Backoff: 1,
		Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
		Credentials: creds, Now: func() time.Time { return time.Unix(0, generation) },
	}, log)
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	return w
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// A product-read turn whose end is proven: the launcher removes the attempt CLI folder, then the
// root with the work directory and the attachments goes.
func TestProductReadTurnWithAProvenEndRemovesItsRootThroughTheLauncher(t *testing.T) {
	t.Parallel()
	binding, executor, state := &fakeBinding{}, &productCLI{}, t.TempDir()
	w := productHost(t, binding, executor, journal(t), state, nil, nil)
	env := envelope()
	env.Tools = producttools.Catalog
	w.Handle(context.Background(), env)
	executor.mu.Lock()
	turn := executor.turn
	executor.mu.Unlock()
	root := filepath.Join(state, "sessions", "tool-a1")
	if turn.Workdir != filepath.Join(root, "work") || filepath.Dir(filepath.Dir(turn.CLIHome)) != filepath.Join(root, "attempts") {
		t.Fatalf("workdir %q CLI folder %q", turn.Workdir, turn.CLIHome)
	}
	if len(binding.cleaned) != 1 || !strings.HasSuffix(binding.cleaned[0], "|"+filepath.Dir(turn.CLIHome)) {
		t.Fatalf("the launcher must remove the attempt root: %v", binding.cleaned)
	}
	if exists(root) {
		t.Fatalf("a proven product-read turn left its root: %s", root)
	}
}

// The launcher's refusal (a live record names the session root) is not an error of the turn: the
// root stays with everything in it and the next sweep tries again.
func TestProductReadRootStaysWhenTheLauncherRefusesItsCleanup(t *testing.T) {
	t.Parallel()
	binding, executor, state := &fakeBinding{cleanErr: errors.New("refused (exit 126)")}, &productCLI{}, t.TempDir()
	var logs bytes.Buffer
	w := productHost(t, binding, executor, journal(t), state, &logs, nil)
	env := envelope()
	env.Tools = producttools.Catalog
	w.Handle(context.Background(), env)
	root := filepath.Join(state, "sessions", "tool-a1")
	if !exists(root) || !exists(filepath.Join(root, "attempts")) {
		t.Fatalf("a root the launcher refused to clean must stay: %s", root)
	}
	if !strings.Contains(logs.String(), "event="+hostworker.EventAttemptRootNotRemoved) {
		t.Fatalf("the refusal must be logged: %s", logs.String())
	}
}

// A product-read turn whose end is unproven keeps the work directory, the attachments, the root
// and the attempt CLI folder, and the launcher is not asked to remove anything; a restart's sweep
// keeps them too while the journal still lists the attempt, and removes them once it does not.
func TestProductReadTurnWithAnUnprovenEndKeepsEverythingAcrossTheStartupSweep(t *testing.T) {
	t.Parallel()
	binding, executor, state := &fakeBinding{}, &productCLI{err: &ports.RecoveryError{Turn: "x"}}, t.TempDir()
	// A journal with turn marks: the run carries the derived launcher turn id the marker names.
	w := productHost(t, binding, executor, &pendingProofJournal{memoryJournal: journal(t)}, state, nil, nil)
	env := envelope()
	env.Tools = producttools.Catalog
	w.Handle(context.Background(), env)
	executor.mu.Lock()
	turn := executor.turn
	executor.mu.Unlock()
	root := filepath.Join(state, "sessions", "tool-a1")
	kept := []string{
		turn.Workdir, filepath.Join(turn.Workdir, "written"), filepath.Join(turn.Workdir, ".attachments", "a1", "fetched"),
		filepath.Join(turn.CLIHome, "state.db"),
	}
	for _, path := range kept {
		if !exists(path) {
			t.Errorf("an unproven product-read turn lost %s", path)
		}
	}
	if len(binding.cleaned) != 0 {
		t.Fatalf("the launcher was asked to remove %v", binding.cleaned)
	}

	// The restart: the journal still waits for the proof of attempt a1, then has it.
	var logs bytes.Buffer
	pending := &pendingProofJournal{memoryJournal: journal(t), turns: []ports.ProvableTurn{{AttemptID: "a1", Fence: 7, PrincipalID: "h-codex"}}}
	stop := func(string) error { return errors.New("not proven") }
	run := func(j ports.ReceiptJournal) {
		restarted := productHost(t, binding, executor, j, state, &logs, stop)
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		if err := restarted.Run(ctx); err != nil {
			t.Fatal(err)
		}
	}
	run(pending)
	for _, path := range kept {
		if !exists(path) {
			t.Errorf("the startup sweep removed %s of a turn whose stop is not proven", path)
		}
	}
	if !strings.Contains(logs.String(), "event="+hostworker.EventSessionRootsKept) || !strings.Contains(logs.String(), "stop_unproven") {
		t.Fatalf("a kept root must be logged: %s", logs.String())
	}
	// The journal no longer lists the attempt, but the marker still holds the root while the
	// launcher refuses the proof of its turn.
	pending.turns = nil
	run(pending)
	if !exists(root) {
		t.Fatalf("the sweep removed a marked root whose stop the launcher did not prove: %s", root)
	}
	// Proven: the launcher clears the attempt CLI folder, then the root goes.
	stop = func(string) error { return nil }
	run(pending)
	if exists(root) {
		t.Fatalf("the root of a proven turn must go: %s", root)
	}
	if len(binding.cleaned) != 1 {
		t.Fatalf("the CLI folder goes through the launcher: %v", binding.cleaned)
	}
}

// A journal that cannot list the unproven turns shows nothing to be dead: the sweep keeps every
// product-read root and says so.
func TestStartupSweepKeepsEveryProductReadRootWhenTheJournalCannotListProofs(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	root := filepath.Join(state, "sessions", "tool-old", "work")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	failing := &pendingProofJournal{memoryJournal: journal(t), listErr: errors.New("journal unreadable")}
	w := productHost(t, &fakeBinding{}, &productCLI{}, failing, state, &logs, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := w.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if !exists(root) {
		t.Fatal("the sweep removed a root without knowing which turns are unproven")
	}
	if !strings.Contains(logs.String(), "proofs_not_listed") {
		t.Fatalf("the reason must be logged: %s", logs.String())
	}
}
