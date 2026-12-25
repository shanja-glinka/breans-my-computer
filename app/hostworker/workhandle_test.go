package hostworker_test

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// workCLI is a CLI adapter that can probe and run the folder profile; its probes always pass.
type workCLI struct{ *cli }

func (w workCLI) ProbeWorkspace(context.Context, string, string, []string) (orch.CanaryReport, error) {
	var r orch.CanaryReport
	for range 12 {
		r.Results = append(r.Results, orch.CanaryResult{Name: "c", Want: "denied", Got: "denied"})
	}
	return r, nil
}

func (w workCLI) RunWorkspace(context.Context, ports.Turn, orch.WorkspaceProfile, chan<- ports.TurnEvent) (ports.TurnResult, error) {
	return ports.TurnResult{}, nil
}

func announced(t *testing.T, infos []ports.ExecutorInfo) string {
	t.Helper()
	for _, info := range infos {
		if info.Executor == "codex" {
			return string(info.Capabilities)
		}
	}
	return ""
}

// A changed binary withdraws the Work capabilities on the real path of a turn: the grant is refused with the capability code
// before any process, no later registration announces the capabilities again without a new probe, and the old probe lets nothing through.
func TestAChangedBinaryWithdrawsTheWorkCapabilitiesOnTheRealPathOfATurn(t *testing.T) {
	t.Parallel()
	l := &link{}
	exec := workCLI{&cli{l: l, digest: "d1"}}
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": exec}, Backoff: time.Millisecond,
		Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
		Credentials: credentials{}, Now: func() time.Time { return time.Unix(0, generation) },
		Work: &hostworker.WorkHost{ProbeRoot: t.TempDir()},
	}, slog.New(slog.DiscardHandler))
	if got := announced(t, w.Probe(context.Background())); !strings.Contains(got, "workspace.write") {
		t.Fatalf("the probe earned nothing: %s", got)
	}
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	env := envelope()
	env.Authority.Origin, env.Authority.PersonalHostID = orch.OriginCoreWork.Scope(), "h"
	env.Authority.WorkspaceMode, env.Authority.GrantedCapabilities = "write", []string{"workspace.write"}
	env.Authority.RequesterID, env.Authority.BudgetOwnerID, env.Authority.PersonalWorkerGeneration = "owner", "owner", 1
	if err := env.Authority.Validate(); err != nil {
		t.Fatalf("the Work authority is not valid: %v", err)
	}
	// The binary is replaced after the registration.
	exec.digest = "d2"
	w.Handle(context.Background(), env)
	l.mu.Lock()
	var got []orch.Receipt
	got = append(got, l.receipts...)
	l.mu.Unlock()
	if len(got) != 1 || got[0].Kind != orch.ReceiptNoSend || !strings.Contains(string(got[0].Body), "capability_missing") {
		t.Fatalf("a Work grant on a changed binary got %+v, want a no_send with capability_missing", got)
	}
	// The withdrawal reached the Orchestrator: the last registration lists the executor without the Work capabilities, and the one
	// before it, from the start, with them.
	l.mu.Lock()
	regs := append([]ports.HostRegistration(nil), l.registrations...)
	l.mu.Unlock()
	if len(regs) < 2 {
		t.Fatalf("%d registrations; the withdrawal was not announced", len(regs))
	}
	if first := announced(t, regs[len(regs)-2].Executors); !strings.Contains(first, "workspace.write") {
		t.Fatalf("the registration before the change lacks the capabilities: %s", first)
	}
	last := regs[len(regs)-1]
	if got := announced(t, last.Executors); got == "" || strings.Contains(got, "workspace.") || strings.Contains(got, "mcp:") {
		t.Fatalf("the registration after the binary changed still announces Work capabilities: %q", got)
	}
	if last.Generation <= regs[len(regs)-2].Generation {
		t.Fatalf("the re-announcement did not take a newer generation: %d after %d", last.Generation, regs[len(regs)-2].Generation)
	}
	// The binary is back as it was, but the old probe is gone: nothing is announced until a new probe has passed.
	exec.digest = "d1"
	if got := announced(t, w.Probe(context.Background())); !strings.Contains(got, "workspace.write") {
		t.Fatalf("a new probe on the returned binary must earn the capability again: %s", got)
	}
}

// workVersionCLI is a Work-capable CLI that reports a version and a feature, so a change of version alone can be staged.
type workVersionCLI struct {
	workCLI
	version string
}

func (v *workVersionCLI) Probe(ctx context.Context) (ports.Capabilities, error) {
	caps, err := v.workCLI.Probe(ctx)
	caps.CLIVersion, caps.Features = v.version, []string{"start"}
	return caps, err
}

// workHandleFixture is a registered worker whose CLI earned the Work capabilities, and a Work envelope for it.
func workHandleFixture(t *testing.T, exec ports.CLIExecutor) (*link, *hostworker.Worker, ports.Envelope) {
	t.Helper()
	l := &link{}
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": exec}, Backoff: time.Millisecond,
		Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
		Credentials: credentials{}, Now: func() time.Time { return time.Unix(0, generation) },
		Work: &hostworker.WorkHost{ProbeRoot: t.TempDir()},
	}, slog.New(slog.DiscardHandler))
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	env := envelope()
	env.Authority.Origin, env.Authority.PersonalHostID = orch.OriginCoreWork.Scope(), "h"
	env.Authority.WorkspaceMode, env.Authority.GrantedCapabilities = "write", []string{"workspace.write"}
	env.Authority.RequesterID, env.Authority.BudgetOwnerID, env.Authority.PersonalWorkerGeneration = "owner", "owner", 1
	if err := env.Authority.Validate(); err != nil {
		t.Fatalf("the Work authority is not valid: %v", err)
	}
	return l, w, env
}

func (l *link) lastRegistration() ports.HostRegistration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.registrations[len(l.registrations)-1]
}

// A changed version with the same binary is caught by the grant's own check, and it too reaches the Orchestrator; the executor
// stays announced for ordinary turns.
func TestAChangedVersionWithdrawsTheWorkCapabilitiesAtTheOrchestratorToo(t *testing.T) {
	t.Parallel()
	exec := &workVersionCLI{workCLI: workCLI{&cli{digest: "d1"}}, version: "0.166.0"}
	l, w, env := workHandleFixture(t, exec)
	exec.l = l
	if got := announced(t, l.lastRegistration().Executors); !strings.Contains(got, "workspace.write") {
		t.Fatalf("the start registration lacks the capabilities: %s", got)
	}
	before := len(l.registrations)
	exec.version = "0.167.0"
	w.Handle(context.Background(), env)
	last := l.lastRegistration()
	if len(l.registrations) != before+1 {
		t.Fatalf("%d registrations after the change, want %d", len(l.registrations), before+1)
	}
	got := announced(t, last.Executors)
	if strings.Contains(got, "workspace.") || !strings.Contains(got, "start") {
		t.Fatalf("after the version changed the executor announces %q; want its ordinary features without the Work ones", got)
	}
	// Nothing new is withdrawn by a further grant on the same stale probe, so nothing more is sent.
	w.Handle(context.Background(), env)
	if len(l.registrations) != before+1 {
		t.Fatalf("a repeated refusal sent %d registrations", len(l.registrations)-before)
	}
}

// An announcement that did not reach the Orchestrator is sent again at the next refusal.
func TestAFailedAnnouncementOfTheWithdrawalIsRetried(t *testing.T) {
	t.Parallel()
	exec := workCLI{&cli{digest: "d1"}}
	l, w, env := workHandleFixture(t, exec)
	exec.l = l
	exec.digest = "d2"
	l.mu.Lock()
	l.failRegistrations = 1
	l.mu.Unlock()
	w.Handle(context.Background(), env)
	if got := announced(t, l.lastRegistration().Executors); strings.Contains(got, "workspace.") {
		t.Fatalf("the failed attempt was built with the capabilities: %s", got)
	}
	n := len(l.registrations)
	env2 := env
	env2.AttemptID, env2.Fence = "attempt-2", 2
	env2.Permit.AttemptID = "attempt-2"
	w.Handle(context.Background(), env2)
	if len(l.registrations) != n+1 {
		t.Fatalf("the withdrawal was not announced again: %d registrations, want %d", len(l.registrations), n+1)
	}
}

// A registration and refusals that withdraw at the same time do not race and do not lose the withdrawal.
func TestRegistrationsAndWithdrawalsMayRunTogether(t *testing.T) {
	t.Parallel()
	exec := workCLI{&cli{digest: "d1"}}
	l, w, env := workHandleFixture(t, exec)
	exec.l = l
	exec.digest = "d2"
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 5 {
			_ = w.Register(context.Background())
		}
	}()
	w.Handle(context.Background(), env)
	<-done
	// A full registration probes the changed binary again and may earn the capabilities anew on it (a verified binary); what must
	// never be announced is the capabilities of the old probe on the old binary.
	last := l.lastRegistration()
	for _, info := range last.Executors {
		if strings.Contains(string(info.Capabilities), "workspace.") && info.BinaryDigest != "d2" {
			t.Fatalf("the last registration announces the capabilities of the old probe: %+v", info)
		}
	}
}

// A full registration whose Work probe is still running when a turn sees another binary must not bring the old binary's
// capabilities back (review item 16, round 3): the probe's result is dropped, and no registration after the change announces them.
func TestAWorkProbeThatStartedBeforeAWithdrawalDoesNotPublishItsResult(t *testing.T) {
	t.Parallel()
	exec := workCLI{&cli{digest: "d1"}}
	l, w, env := workHandleFixture(t, exec)
	exec.l = l
	paused, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w.PauseWorkProbePublish(func(string) {
		once.Do(func() {
			close(paused)
			<-release
		})
	})
	before := len(l.registrations)
	registered := make(chan error, 1)
	go func() { registered <- w.Register(context.Background()) }()
	<-paused // the probe has tried binary d1 and waits to publish
	exec.digest = "d2"
	env.HostGeneration = w.Generation()
	w.Handle(context.Background(), env) // sees d2, withdraws; the registration holds the lock, so the announcement is skipped
	close(release)
	if err := <-registered; err != nil {
		t.Fatal(err)
	}
	l.mu.Lock()
	regs := append([]ports.HostRegistration(nil), l.registrations[before:]...)
	l.mu.Unlock()
	if len(regs) == 0 {
		t.Fatal("nothing was registered")
	}
	for i, reg := range regs {
		if got := announced(t, reg.Executors); strings.Contains(got, "workspace.") {
			t.Fatalf("registration %d after the change announces the capabilities of the old probe: %s", i, got)
		}
	}
	// A probe that starts after the withdrawal, on the binary that runs now, earns them again.
	if got := announced(t, w.Probe(context.Background())); !strings.Contains(got, "workspace.write") {
		t.Fatalf("a new probe on d2 earned nothing: %s", got)
	}
}

// blockableCLI is a Work-capable CLI that can be reported blocked, and whose name is its own.
type blockableCLI struct {
	workCLI
	name    string
	blocked atomic.Bool
}

func (b *blockableCLI) Probe(ctx context.Context) (ports.Capabilities, error) {
	caps, err := b.workCLI.Probe(ctx)
	caps.Executor, caps.Features, caps.CLIVersion = b.name, []string{"start"}, b.name+"-version"
	if b.blocked.Load() {
		caps.Blocked = "version"
	}
	return caps, err
}

// An executor the last full registration left out is not brought back by a later re-announcement of another one (review item 26).
func TestAnExecutorLeftOutByTheLastRegistrationIsNotReannounced(t *testing.T) {
	t.Parallel()
	l := &link{}
	a := &blockableCLI{workCLI: workCLI{&cli{l: l, digest: "da"}}, name: "codex"}
	b := &blockableCLI{workCLI: workCLI{&cli{l: l, digest: "db"}}, name: "claude"}
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": a, "claude": b}, Backoff: time.Millisecond,
		Principals: []ports.PrincipalInfo{
			{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}},
			{ID: "h-claude", Provider: "claude", AuthMode: "cli_login", Executors: []string{"claude"}},
		},
		Credentials: credentials{}, Now: func() time.Time { return time.Unix(0, generation) },
		Work: &hostworker.WorkHost{ProbeRoot: t.TempDir()},
	}, slog.New(slog.DiscardHandler))
	ctx := context.Background()
	if err := w.Register(ctx); err != nil {
		t.Fatal(err)
	}
	has := func(reg ports.HostRegistration, executor string) bool {
		for _, info := range reg.Executors {
			if info.Executor == executor {
				return true
			}
		}
		return false
	}
	if reg := l.lastRegistration(); !has(reg, "codex") || !has(reg, "claude") {
		t.Fatalf("both executors are expected in the first registration: %+v", reg.Executors)
	}
	versions := w.RegisteredVersions()
	if len(versions) != 2 || versions["codex"] != "codex-version" || versions["claude"] != "claude-version" {
		t.Fatalf("missing registered versions: %v", versions)
	}
	a.blocked.Store(true)
	if err := w.Register(ctx); err != nil {
		t.Fatal(err)
	}
	if next := w.RegisteredVersions(); len(next) != 1 || next["claude"] != versions["claude"] || len(versions) != 2 {
		t.Fatalf("registration snapshot before %v, after %v", versions, next)
	}
	if reg := l.lastRegistration(); has(reg, "codex") || !has(reg, "claude") {
		t.Fatalf("the blocked executor must be left out: %+v", reg.Executors)
	}
	// B's binary changes; a turn on B withdraws its admission and announces it.
	b.digest = "db2"
	env := envelope()
	env.Executor, env.PrincipalID, env.SelectedRoute.PrincipalID, env.SelectedRoute.Executor = "claude", "h-claude", "h-claude", "claude"
	env.SelectedRoute.Provider = "claude"
	env.Authority.AllowedRoutes = []orch.ProviderRoute{*env.SelectedRoute}
	env.Authority.Origin, env.Authority.PersonalHostID = orch.OriginCoreWork.Scope(), "h"
	env.Authority.WorkspaceMode, env.Authority.GrantedCapabilities = "write", []string{"workspace.write"}
	env.Authority.RequesterID, env.Authority.BudgetOwnerID, env.Authority.PersonalWorkerGeneration = "owner", "owner", 1
	env.HostGeneration = w.Generation()
	before := len(l.registrations)
	w.Handle(ctx, env)
	if len(l.registrations) != before+1 {
		t.Fatalf("%d registrations after the withdrawal, want %d; receipts %+v", len(l.registrations), before+1, l.receipts)
	}
	last := l.lastRegistration()
	if has(last, "codex") {
		t.Fatalf("the executor left out by the last registration was announced again: %+v", last.Executors)
	}
	if !has(last, "claude") || strings.Contains(announcedOf(t, last.Executors, "claude"), "workspace.") {
		t.Fatalf("claude must stay announced without Work capabilities: %+v", last.Executors)
	}
}

func announcedOf(t *testing.T, infos []ports.ExecutorInfo, executor string) string {
	t.Helper()
	for _, info := range infos {
		if info.Executor == executor {
			return string(info.Capabilities)
		}
	}
	return ""
}

// A registration that left an executor out but did not reach the Orchestrator leaves the obligation to announce the exclusion: the
// next Work turn the server sends to that executor is refused as unavailable, and that refusal delivers it (review item 27).
func TestAnExclusionThatDidNotReachTheOrchestratorIsAnnouncedByTheNextRefusal(t *testing.T) {
	t.Parallel()
	l := &link{}
	a := &blockableCLI{workCLI: workCLI{&cli{l: l, digest: "da"}}, name: "codex"}
	b := &blockableCLI{workCLI: workCLI{&cli{l: l, digest: "db"}}, name: "claude"}
	w := hostworker.New(l, hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": a, "claude": b}, Backoff: time.Millisecond,
		Principals: []ports.PrincipalInfo{
			{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}},
			{ID: "h-claude", Provider: "claude", AuthMode: "cli_login", Executors: []string{"claude"}},
		},
		Credentials: credentials{}, Now: func() time.Time { return time.Unix(0, generation) },
		Work: &hostworker.WorkHost{ProbeRoot: t.TempDir()},
	}, slog.New(slog.DiscardHandler))
	ctx := context.Background()
	if err := w.Register(ctx); err != nil {
		t.Fatal(err)
	}
	if got := announcedOf(t, l.lastRegistration().Executors, "codex"); !strings.Contains(got, "workspace.write") {
		t.Fatalf("codex was not announced with the Work capabilities: %s", got)
	}
	// The next full registration finds codex blocked, and cannot be delivered.
	a.blocked.Store(true)
	l.mu.Lock()
	l.failRegistrations = 1
	l.mu.Unlock()
	if err := w.Register(ctx); err == nil {
		t.Fatal("the registration was expected to fail")
	}
	// The server still lists codex and sends it a Work turn.
	env := envelope()
	env.Authority.Origin, env.Authority.PersonalHostID = orch.OriginCoreWork.Scope(), "h"
	env.Authority.WorkspaceMode, env.Authority.GrantedCapabilities = "write", []string{"workspace.write"}
	env.Authority.RequesterID, env.Authority.BudgetOwnerID, env.Authority.PersonalWorkerGeneration = "owner", "owner", 1
	env.HostGeneration = w.Generation()
	before := len(l.registrations)
	w.Handle(ctx, env)
	l.mu.Lock()
	refused := len(l.receipts) == 1 && l.receipts[0].Kind == orch.ReceiptNoSend && strings.Contains(string(l.receipts[0].Body), "executor_unavailable")
	l.mu.Unlock()
	if !refused {
		t.Fatalf("the turn on the excluded executor was not refused as unavailable: %+v", l.receipts)
	}
	if len(l.registrations) != before+1 {
		t.Fatalf("%d registrations after the refusal, want %d", len(l.registrations), before+1)
	}
	last := l.lastRegistration()
	for _, info := range last.Executors {
		if info.Executor == "codex" {
			t.Fatalf("the excluded executor is still announced: %+v", last.Executors)
		}
	}
	if announcedOf(t, last.Executors, "claude") == "" {
		t.Fatalf("claude must stay announced: %+v", last.Executors)
	}
	// Once delivered, a further refusal sends nothing more.
	env2 := env
	env2.AttemptID, env2.Fence, env2.Permit.AttemptID, env2.HostGeneration = "attempt-2", 2, "attempt-2", w.Generation()
	w.Handle(ctx, env2)
	if len(l.registrations) != before+1 {
		t.Fatalf("a repeated refusal sent %d more registrations", len(l.registrations)-before-1)
	}
}

// modeCLI is a Work-capable CLI whose write-mode sandbox probe can be made to fail.
type modeCLI struct {
	workCLI
	failWrite atomic.Bool
}

func (m *modeCLI) ProbeWorkspace(ctx context.Context, root, mode string, readRoots []string) (orch.CanaryReport, error) {
	report, err := m.workCLI.ProbeWorkspace(ctx, root, mode, readRoots)
	if mode == "write" && m.failWrite.Load() {
		report.Results[0].Got = "allowed"
	}
	return report, err
}

// The inventory the Orchestrator holds is what is compared with the inventory the worker would announce now, whatever lost the
// difference (review item 28, after 16, 26 and 27): here a capability, not an executor and not a binary, is lost by a probe whose
// registration did not arrive. The next refusal pays the debt once; a capability earned again goes out with the next registration.
func TestALostCapabilityWhoseRegistrationDidNotArriveIsAnnouncedByTheNextRefusal(t *testing.T) {
	t.Parallel()
	exec := &modeCLI{workCLI: workCLI{&cli{digest: "d1"}}}
	l, w, env := workHandleFixture(t, exec)
	exec.l = l
	ctx := context.Background()
	if got := announced(t, l.lastRegistration().Executors); !strings.Contains(got, "workspace.write") || !strings.Contains(got, "workspace.read") {
		t.Fatalf("the confirmed inventory lacks the capabilities: %s", got)
	}
	// The write sandbox probe no longer passes, and the registration that found it does not arrive.
	exec.failWrite.Store(true)
	l.mu.Lock()
	l.failRegistrations = 1
	l.mu.Unlock()
	if err := w.Register(ctx); err == nil {
		t.Fatal("the registration was expected to fail")
	}
	before := len(l.registrations)
	env.HostGeneration = w.Generation()
	w.Handle(ctx, env) // the server still sends a write turn
	l.mu.Lock()
	refused := len(l.receipts) == 1 && strings.Contains(string(l.receipts[0].Body), "capability_missing")
	l.mu.Unlock()
	if !refused {
		t.Fatalf("the write turn was not refused with capability_missing: %+v", l.receipts)
	}
	if len(l.registrations) != before+1 {
		t.Fatalf("%d registrations after the refusal, want %d", len(l.registrations), before+1)
	}
	got := announced(t, l.lastRegistration().Executors)
	if strings.Contains(got, "workspace.write") || !strings.Contains(got, "workspace.read") {
		t.Fatalf("the paid inventory is %s; want read without write", got)
	}
	// Paid: a repeated refusal sends nothing.
	env2 := env
	env2.AttemptID, env2.Fence, env2.Permit.AttemptID, env2.HostGeneration = "attempt-2", 2, "attempt-2", w.Generation()
	w.Handle(ctx, env2)
	if len(l.registrations) != before+1 {
		t.Fatalf("a repeated refusal sent %d more registrations", len(l.registrations)-before-1)
	}
	// The capability is earned again by a new successful probe: an ordinary registration announces it, and nothing is owed after it.
	exec.failWrite.Store(false)
	if err := w.Register(ctx); err != nil {
		t.Fatal(err)
	}
	if len(l.registrations) != before+2 {
		t.Fatalf("%d registrations after the capability returned, want %d", len(l.registrations), before+2)
	}
	if got := announced(t, l.lastRegistration().Executors); !strings.Contains(got, "workspace.write") {
		t.Fatalf("the returned capability is not announced: %s", got)
	}
}
