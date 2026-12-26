package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostjournal"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/productmcp"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

const (
	// jobStateEnv makes this test binary the program that is killed in the middle of a leg.
	jobStateEnv = "BREANS_TEST_JOB_STATE"
	// jobScriptEnv makes it the CLI of a leg, which runs the script in the folder.
	jobScriptEnv = "BREANS_TEST_JOB_SCRIPT"
)

type jobLink struct {
	ports.HostLink
	ports.ComputerHelpLink
	mu    sync.Mutex
	taken []orch.Receipt
}

func (*jobLink) Register(_ context.Context, r ports.HostRegistration) (result ports.RegistrationResult, lease, poll time.Duration, err error) {
	result.Generation = r.Generation
	for _, p := range r.Principals {
		result.Bindings = append(result.Bindings, ports.BindingResult{ID: p.ID, Status: ports.BindingAccepted})
	}
	return result, time.Second, time.Second, nil
}
func (*jobLink) Heartbeat(context.Context, string, int64) (bool, error) { return false, nil }
func (*jobLink) Dispatching(context.Context, string, int64) error       { return nil }
func (l *jobLink) Receipts(_ context.Context, _ string, r []orch.Receipt) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.taken = append(l.taken, r...)
	return nil
}

// last returns the final receipt of the attempt, "" when it has none.
func (l *jobLink) last(attemptID string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := ""
	for _, r := range l.taken {
		if r.AttemptID == attemptID && (r.Kind == orch.ReceiptResult || r.Kind == orch.ReceiptError || r.Kind == orch.ReceiptNoSend) {
			out = string(r.Kind) + " " + string(r.Body)
		}
	}
	return out
}

type jobCredentials struct{}

func (jobCredentials) Version(context.Context, string) (string, error) { return "v1", nil }
func (jobCredentials) Home(context.Context, string) (string, error) {
	return "/synthetic-login-home", nil
}

// scriptCLI runs a shell script in the folder of the helper as the process group of a turn.
type scriptCLI struct {
	runner processRunner
	script string
}

func (scriptCLI) Probe(context.Context) (ports.Capabilities, error) {
	return ports.Capabilities{Executor: "codex", BinaryDigest: "x"}, nil
}

func (scriptCLI) Run(context.Context, ports.Turn, chan<- ports.TurnEvent) (ports.TurnResult, error) {
	return ports.TurnResult{}, errors.New("a leg runs in its folder")
}

func (scriptCLI) ProbeWorkspace(context.Context, string, string, []string) (orch.CanaryReport, error) {
	return orch.CanaryReport{}, nil
}

func (c scriptCLI) RunWorkspace(ctx context.Context, turn ports.Turn, ws orch.WorkspaceProfile, _ chan<- ports.TurnEvent) (ports.TurnResult, error) {
	// The CLI is this test binary, as a provider's CLI is no program of the system: macOS hides the environment of its own ones, and with it the
	// mark of the run.
	out, err := c.runner.Run(ctx, ports.Process{
		LauncherTurn: turn.LauncherTurn, Argv: []string{os.Args[0], "-test.run=^TestTheCLIOfALeg$"}, Dir: ws.Folder, Env: []string{"PATH=/usr/bin:/bin", jobScriptEnv + "=" + c.script}, Grace: time.Second,
	})
	if err != nil {
		return ports.TurnResult{}, err
	}
	reply, _ := json.Marshal(map[string]string{"reply": string(out)})
	return ports.TurnResult{Output: reply}, nil
}

const jobGeneration = int64(1_700_000_000_000_000_000)

func jobRequest(attempt string, leg int) ports.Envelope {
	route := orch.ProviderRoute{ConnectionID: "personal:mac", ConnectionGeneration: 1, GrantID: "grant", GrantGeneration: 1, PolicyID: "policy", PolicyRevision: 1, CredentialOwnerID: "owner", CredentialGeneration: 1, PrincipalID: "mac-codex", CredentialVersion: "v1", Provider: "codex", AuthKind: "cli_login", Executor: "codex", Model: "model", CapabilityRevision: 1}
	authority := &orch.ProviderAuthority{
		Origin: "thread", ContainerID: "chat", IntentID: "intent", SubjectID: "subject", RequesterID: "owner", BudgetOwnerID: "owner", AgentID: "agent", BehaviorVersion: 1,
		PersonalHostID: "mac", PersonalWorkerGeneration: 1,
		FundingPlanID: "funding", FundingRevision: 1, RootOperationID: "root", WorkClass: "dialogue", ContextRevisionID: "revision", ContextManifestDigest: "digest", VisibilityEpoch: 1,
		Bounds: orch.ProviderBounds{InputTokens: 1000, OutputTokens: 1000, MaxInputBytes: 1 << 20, DurationMS: 3_600_000}, AllowedRoutes: []orch.ProviderRoute{route},
	}
	return ports.Envelope{
		Mode: ports.ModeStart, Model: "model", Authority: authority, SelectedRoute: &route, Limits: ports.Limits{TimeoutMS: 3_600_000},
		Payload: ports.Payload{
			ContextMode: "reconstruct", ContextRevisionID: "revision", ContextManifestDigest: "digest", ContextVisibilityEpoch: 1, ContextInputBytes: 1, NoSessionPersistence: true,
			LoopParent: &orchv1.LoopParent{TaskID: "task", ActionKey: "thread:turn:call", CallID: "call", Workspace: true, Job: &orchv1.LoopJob{Key: "job", Leg: leg, Shown: min(leg-1, 1)}},
		},
		AttemptID: attempt, Fence: 7, Executor: "codex", Tools: "none", SpecDigest: []byte("d"), LeaseTTL: 600 * time.Millisecond,
		PrincipalID: "mac-codex", CredentialVersion: "v1", HostGeneration: jobGeneration,
		Permit: ports.Permit{AttemptID: attempt, SpecDigest: []byte("d"), ReservationKey: "r"},
	}
}

// jobProgram is the part of the program that runs legs, over the state directory: undecided stands for what Reap answered, nil runs Reap.
func jobProgram(t *testing.T, state string, link *jobLink, undecided []int) func(script, attempt string, leg int) {
	t.Helper()
	groups, err := processhost.NewRegistry(filepath.Join(state, "children"))
	if err != nil {
		t.Fatal(err)
	}
	reaped := processhost.ReapResult{Undecided: undecided}
	if undecided == nil {
		reaped, err = groups.Reap(t.Context(), time.Second)
		if err != nil {
			t.Fatal(err)
		}
	}
	journal, err := hostjournal.New(filepath.Join(state, "receipts"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })
	log := slog.New(slog.DiscardHandler)
	proof := hostworker.TurnProof{
		Journal: hostworker.JobProofs{TurnProofJournal: journal, GoneAfter: journal.TurnGoneAfter, StateRoot: state}, Stop: earlierTurnEnded(reaped), Log: log,
	}
	if err := proof.Prove(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := journal.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	return func(script, attempt string, leg int) {
		w := hostworker.New(link, hostworker.Config{
			HostID: "mac", StateRoot: state, Journal: journal, Personal: true, Work: &hostworker.WorkHost{}, ToolServers: productmcp.Factory{}, Backoff: time.Millisecond,
			Executors:   map[string]ports.CLIExecutor{"codex": scriptCLI{runner: processRunner{groups: groups}, script: script}},
			Principals:  []ports.PrincipalInfo{{ID: "mac-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
			Credentials: jobCredentials{}, Now: func() time.Time { return time.Unix(0, jobGeneration) },
		}, log)
		if err := w.Register(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := w.Replay(t.Context()); err != nil {
			t.Fatal(err)
		}
		w.Handle(t.Context(), jobRequest(attempt, leg))
	}
}

// TestTheCLIOfALeg is not a test of its own: it is the CLI [scriptCLI] runs.
func TestTheCLIOfALeg(t *testing.T) {
	script := os.Getenv(jobScriptEnv)
	if script == "" {
		t.Skip("run by TestAJobOutlivesAKilledProgram")
	}
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", script)
	cmd.Stdout = os.Stdout
	if err := cmd.Run(); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

// TestTheProgramKilledInALeg is not a test of its own: it is the program TestAJobOutlivesAKilledProgram kills.
func TestTheProgramKilledInALeg(t *testing.T) {
	state := os.Getenv(jobStateEnv)
	if state == "" {
		t.Skip("run by TestAJobOutlivesAKilledProgram")
	}
	link := &jobLink{}
	run := jobProgram(t, state, link, nil)
	run("echo one > out/one.csv; echo 'step 1 done' > NOTES.md", "a-1", 1)
	t.Log(link.last("a-1"))
	run("echo 'step 2 done' >> NOTES.md; echo $$ > pid; sleep 300", "a-2", 2)
}

// D-238: the program is killed in the middle of a leg while its CLI goes on. The folder, the notes and the record of the sent files stay; the
// next leg does not start beside that CLI, and once it is ended and its end is known, the next leg goes on and sends only what is new.
func TestAJobOutlivesAKilledProgram(t *testing.T) {
	state := t.TempDir()
	program := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestTheProgramKilledInALeg$", "-test.v")
	program.Env = append(os.Environ(), jobStateEnv+"="+state)
	var said bytes.Buffer
	program.Stdout = &said
	if err := program.Start(); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		found, _ := filepath.Glob(filepath.Join(state, "sessions", "job-*", name))
		if len(found) != 1 {
			return ""
		}
		raw, _ := os.ReadFile(found[0])
		return strings.TrimSpace(string(raw))
	}
	for deadline := time.Now().Add(30 * time.Second); read("files/pid") == ""; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			_ = program.Process.Kill()
			_ = program.Wait()
			t.Fatalf("the leg did not start: %s", said.String())
		}
	}
	if err := program.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = program.Wait()
	pid, err := strconv.Atoi(read("files/pid"))
	if err != nil {
		t.Fatal(err)
	}
	alive := func() bool { return syscall.Kill(pid, 0) == nil }
	t.Cleanup(func() {
		if alive() {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})
	if !alive() || read("files/NOTES.md") != "step 1 done\nstep 2 done" || !strings.Contains(read("job.json"), `"sent":["`) {
		t.Fatalf("after the kill: CLI alive %v, notes %q, record %s", alive(), read("files/NOTES.md"), read("job.json"))
	}
	t.Logf("killed: CLI %d still runs; record %s", pid, read("job.json"))

	const next = "cat NOTES.md; echo two > out/two.csv"
	t.Run("the end of the CLI is not known", func(t *testing.T) {
		link := &jobLink{}
		jobProgram(t, state, link, []int{pid})(next, "a-3", 3)
		if got := link.last("a-3"); !strings.HasPrefix(got, "no_send") || !strings.Contains(got, "task_session_unproven") || !alive() {
			t.Fatalf("the next leg beside a running CLI: %s", got)
		}
		if got := link.last("a-2"); !strings.Contains(got, "dispatch_interrupted") {
			t.Fatalf("the lost leg: %s", got)
		}
	})
	t.Run("the CLI is ended first", func(t *testing.T) {
		link := &jobLink{}
		jobProgram(t, state, link, nil)(next, "a-4", 3)
		if alive() {
			t.Fatal("the CLI of the killed program still runs")
		}
		if got := link.last("a-2"); !strings.Contains(got, "process_gone") || !strings.Contains(got, "ranMs") {
			t.Fatalf("the lost leg: %s", got)
		}
		got := link.last("a-4")
		if !strings.HasPrefix(got, "result") || !strings.Contains(got, "step 2 done") || !strings.Contains(got, "two.csv") || strings.Contains(got, "one.csv") {
			t.Fatalf("the next leg: %s", got)
		}
		t.Logf("lost leg: %s\nnext leg: %s\nrecord: %s", link.last("a-2"), got, read("job.json"))
	})
}

// TestRetryProvesOnlyTheEarlierTurn exercises the journal after recovery while another turn is running.
func TestRetryProvesOnlyTheEarlierTurn(t *testing.T) {
	state := t.TempDir()
	groups, err := processhost.NewRegistry(filepath.Join(state, "children"))
	if err != nil {
		t.Fatal(err)
	}
	journal, err := hostjournal.New(filepath.Join(state, "receipts"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	start := func(id string) {
		t.Helper()
		if _, err := journal.Begin(ctx, id, 7); err != nil {
			t.Fatal(err)
		}
		if err := journal.Dispatch(ctx, id, 7); err != nil {
			t.Fatal(err)
		}
		if err := journal.MarkTurn(ctx, id, 7, "owner"); err != nil {
			t.Fatal(err)
		}
	}
	start("older")
	left := processhost.ReapResult{Undecided: []int{123}}
	proof := &hostworker.TurnProof{
		Journal: hostworker.JobProofs{TurnProofJournal: journal, GoneAfter: journal.TurnGoneAfter, StateRoot: state},
		Stop:    earlierTurnEnded(left), Log: slog.New(slog.DiscardHandler),
	}
	if err := proof.Prove(ctx); err != nil {
		t.Fatal(err)
	}
	if err := journal.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	start("current")
	retryEarlierTurns(ctx, groups, left, proof, time.Millisecond)
	if err := ctx.Err(); err != nil {
		t.Fatal(err)
	}
	receipts, err := journal.Pending(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var gone []string
	for _, r := range receipts {
		if bytes.Contains(r.Body, []byte("process_gone")) {
			gone = append(gone, r.AttemptID)
		}
	}
	if len(gone) != 1 || gone[0] != "older" {
		t.Fatalf("proofs after retry = %v", gone)
	}
}
