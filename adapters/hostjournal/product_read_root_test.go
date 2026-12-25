package hostjournal_test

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

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostjournal"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// IMPL-059 B2b round 3: a product-read turn whose stop is not proven gets the final receipt
// credential_cleanup_unknown, and with it leaves the journal's list of turns awaiting proof. Its
// root must still survive a restart, until the launcher proves that very turn stopped.

type toolLink struct{ *link }

func (*toolLink) ProductTool(context.Context, string, int64, producttools.Call) (producttools.Result, error) {
	return producttools.Result{}, nil
}

type toolSession struct{}

func (toolSession) Address() string { return "http://127.0.0.1:1" }
func (toolSession) Token() string   { return "synthetic-token" }
func (toolSession) Close() error    { return nil }

type toolServers struct{}

func (toolServers) Start(context.Context, func(context.Context, producttools.Call) (producttools.Result, error)) (ports.ToolSession, error) {
	return toolSession{}, nil
}

// leavingCLI marks the unit as assembled, leaves files where a unit would work, and ends unproven.
type leavingCLI struct {
	mu   sync.Mutex
	turn ports.Turn
	// blockMarker, once, makes the hold marker uncreatable (a directory stands where it goes), the
	// way a full disk would.
	blockMarker bool
}

func (*leavingCLI) Probe(context.Context) (ports.Capabilities, error) {
	return ports.Capabilities{Executor: "codex", BinaryDigest: "x"}, nil
}

func (c *leavingCLI) Run(_ context.Context, turn ports.Turn, _ chan<- ports.TurnEvent) (ports.TurnResult, error) {
	c.mu.Lock()
	c.turn = turn
	block := c.blockMarker
	c.blockMarker = false
	c.mu.Unlock()
	if block {
		if err := os.MkdirAll(filepath.Join(filepath.Dir(turn.Workdir), ".breans-unproven"), 0o700); err != nil {
			return ports.TurnResult{}, err
		}
	}
	if turn.Assembled != nil {
		if err := turn.Assembled(); err != nil {
			return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
		}
	}
	for _, path := range []string{filepath.Join(turn.Workdir, "written"), filepath.Join(turn.Workdir, ".attachments", "a1", "fetched")} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return ports.TurnResult{}, err
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			return ports.TurnResult{}, err
		}
	}
	return ports.TurnResult{}, &ports.RecoveryError{Turn: turn.LauncherTurn}
}

// binderCredentials is the stub credential store that can also remove an attempt root, as the
// launcher's cleanup-root verb does.
type binderCredentials struct {
	credentials
	mu      sync.Mutex
	cleaned []string
}

func (*binderCredentials) PrepareCLIFolder(context.Context, string, string, string, []string) error {
	return nil
}
func (*binderCredentials) VerifyLogin(context.Context, string) error { return nil }
func (b *binderCredentials) CleanupRoot(_ context.Context, turn, path string) error {
	b.mu.Lock()
	b.cleaned = append(b.cleaned, turn)
	b.mu.Unlock()
	return os.RemoveAll(path)
}

func toolWorker(t *testing.T, creds ports.CredentialStore, j *hostjournal.Journal, executor ports.CLIExecutor, state string, logs *bytes.Buffer, stop func(string) error) *hostworker.Worker {
	t.Helper()
	handler := slog.Handler(slog.DiscardHandler)
	if logs != nil {
		handler = slog.NewTextHandler(logs, nil)
	}
	w := hostworker.New(&toolLink{link: &link{}}, hostworker.Config{
		HostID: "h", StateRoot: state, Journal: j, ToolServers: toolServers{}, StopProof: stop,
		Executors: map[string]ports.CLIExecutor{"codex": executor}, Backoff: time.Millisecond,
		Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
		Credentials: creds, Now: func() time.Time { return time.Unix(0, generation) },
	}, slog.New(handler))
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	return w
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestUnprovenProductReadRootSurvivesRestartsUntilItsTurnIsProven(t *testing.T) {
	for name, withCLIFolder := range map[string]bool{"a root without attempts/* (Claude)": false, "a root with an attempt CLI folder (Codex)": true} {
		t.Run(name, func(t *testing.T) {
			state, receipts := t.TempDir(), filepath.Join(t.TempDir(), "receipts")
			creds := &binderCredentials{}
			turn := orch.LauncherTurn("a1", 7)
			root := filepath.Join(state, "sessions", "tool-a1")

			// The run ends unproven: the attempt gets its final receipt credential_cleanup_unknown.
			j, err := hostjournal.New(receipts)
			if err != nil {
				t.Fatal(err)
			}
			l := &link{}
			executor := &leavingCLI{}
			w := hostworker.New(&toolLink{link: l}, hostworker.Config{
				HostID: "h", StateRoot: state, Journal: j, ToolServers: toolServers{},
				Executors: map[string]ports.CLIExecutor{"codex": executor}, Backoff: time.Millisecond,
				Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
				Credentials: creds, Now: func() time.Time { return time.Unix(0, generation) },
			}, slog.New(slog.DiscardHandler))
			if err := w.Register(context.Background()); err != nil {
				t.Fatal(err)
			}
			env := envelope()
			env.Tools = producttools.Catalog
			w.Handle(context.Background(), env)
			if got := kinds(l); got[len(got)-1] != "receipt:error" || !strings.Contains(string(l.receipts[len(l.receipts)-1].Body), "credential_cleanup_unknown") {
				t.Fatalf("the unproven end must be a final error receipt: %v", got)
			}
			if withCLIFolder {
				if err := os.MkdirAll(filepath.Join(root, "attempts", turn, "cli"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if marker, err := os.ReadFile(filepath.Join(root, ".breans-unproven")); err != nil || string(marker) != turn {
				t.Fatalf("the hold marker must name the launcher turn %s: %q %v", turn, marker, err)
			}
			if err := j.Close(); err != nil {
				t.Fatal(err)
			}

			restart := func(stop func(string) error) (*hostjournal.Journal, string) {
				t.Helper()
				var logs bytes.Buffer
				j, err := hostjournal.New(receipts)
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
				defer cancel()
				if err := toolWorker(t, creds, j, executor, state, &logs, stop).Run(ctx); err != nil {
					t.Fatal(err)
				}
				return j, logs.String()
			}

			// Restart: the journal does not list the attempt any more, and the launcher refuses the proof.
			var asked []string
			j, logs := restart(func(turn string) error {
				asked = append(asked, turn)
				return &ports.RecoveryError{Turn: turn}
			})
			if listed, err := j.ProvableTurns(context.Background()); err != nil || len(listed) != 0 {
				t.Fatalf("the attempt has a final receipt and must not be listed: %v %v", listed, err)
			}
			_ = j.Close()
			for _, path := range []string{root, filepath.Join(root, "work", "written"), filepath.Join(root, "work", ".attachments", "a1", "fetched")} {
				if !exists(path) {
					t.Errorf("the restart removed %s of a turn whose stop is not proven", path)
				}
			}
			if len(asked) == 0 || asked[0] != turn {
				t.Errorf("the launcher must be asked for the proof of %s: %v", turn, asked)
			}
			if !strings.Contains(logs, "event=session_roots_kept") || !strings.Contains(logs, "stop_unproven") {
				t.Errorf("the kept root must be logged: %s", logs)
			}

			// Later restart: the proof is given, the root goes (the CLI folder through the launcher).
			j, _ = restart(func(string) error { return nil })
			_ = j.Close()
			if exists(root) {
				t.Fatalf("the root of a proven turn must be removed: %s", root)
			}
			if withCLIFolder != (len(creds.cleaned) == 1 && creds.cleaned[0] == turn) {
				t.Errorf("the attempt CLI folder goes through the launcher: %v", creds.cleaned)
			}
		})
	}
}

// A hold marker that cannot be written must not leave a final receipt without a hold: the attempt
// stays unsealed, the next start closes it as interrupted with its proof pending, and the journal
// keeps listing it until the launcher proves the turn stopped. Later writes are not affected.
func TestFailedHoldMarkerLeavesTheAttemptUnsealedAndTheRootHeldByTheJournal(t *testing.T) {
	state, receipts := t.TempDir(), filepath.Join(t.TempDir(), "receipts")
	creds := &binderCredentials{}
	turn := orch.LauncherTurn("a1", 7)
	root, other := filepath.Join(state, "sessions", "tool-a1"), filepath.Join(state, "sessions", "tool-a2")

	j, err := hostjournal.New(receipts)
	if err != nil {
		t.Fatal(err)
	}
	l := &link{}
	executor := &leavingCLI{blockMarker: true}
	w := hostworker.New(&toolLink{link: l}, hostworker.Config{
		HostID: "h", StateRoot: state, Journal: j, ToolServers: toolServers{},
		Executors: map[string]ports.CLIExecutor{"codex": executor}, Backoff: time.Millisecond,
		Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
		Credentials: creds, Now: func() time.Time { return time.Unix(0, generation) },
	}, slog.New(slog.DiscardHandler))
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	env := envelope()
	env.Tools = producttools.Catalog
	w.Handle(context.Background(), env)
	for _, receipt := range l.receipts {
		if receipt.Kind == orch.ReceiptError || receipt.Kind == orch.ReceiptCancelled || receipt.Kind == orch.ReceiptResult {
			t.Fatalf("a final receipt %s was journaled although the hold marker was not written", receipt.Kind)
		}
	}
	// Space is free again: the next unproven attempt gets its marker as usual and its final receipt.
	if err := os.Remove(filepath.Join(root, ".breans-unproven")); err != nil {
		t.Fatal(err)
	}
	next := envelope()
	next.Tools, next.AttemptID, next.Permit.AttemptID = producttools.Catalog, "a2", "a2"
	w.Handle(context.Background(), next)
	if marker, err := os.ReadFile(filepath.Join(other, ".breans-unproven")); err != nil || string(marker) != orch.LauncherTurn("a2", 7) {
		t.Fatalf("a later marker must be written: %q %v", marker, err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}

	restart := func(stop func(string) error) (*hostjournal.Journal, []string) {
		t.Helper()
		j, err := hostjournal.New(receipts)
		if err != nil {
			t.Fatal(err)
		}
		// The startup stage: the proof of the interrupted turns comes before the journal is recovered.
		var asked []string
		stopping := func(turn string) error {
			asked = append(asked, turn)
			return stop(turn)
		}
		proof := &hostworker.TurnProof{Journal: j, Stop: stopping, Log: slog.New(slog.DiscardHandler)}
		if err := proof.Prove(context.Background()); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		defer cancel()
		if err := toolWorker(t, creds, j, executor, state, nil, stopping).Run(ctx); err != nil {
			t.Fatal(err)
		}
		return j, asked
	}

	// Restart with the proof refused: the root stays and the journal still lists the attempt.
	j, asked := restart(func(turn string) error { return &ports.RecoveryError{Turn: turn} })
	listed, err := j.ProvableTurns(context.Background())
	_ = j.Close()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range listed {
		found = found || (p.AttemptID == "a1" && p.Turn == turn)
	}
	if !found {
		t.Fatalf("the unsealed attempt must still be listed for its proof: %v", listed)
	}
	if !exists(filepath.Join(root, "work", "written")) || !exists(other) {
		t.Fatal("the restart removed the root of a turn whose stop is not proven")
	}
	if !slices.Contains(asked, turn) {
		t.Fatalf("the launcher must be asked for the proof of %s: %v", turn, asked)
	}

	// Restart with the proof given: both roots go.
	j, _ = restart(func(string) error { return nil })
	_ = j.Close()
	if exists(root) || exists(other) {
		t.Fatalf("the roots of proven turns must be removed: %v %v", exists(root), exists(other))
	}
}
