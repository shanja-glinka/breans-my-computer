package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// plCommandRegistry opens a registry under a fresh state root whose candidates lie in home and bin. probe answers the --version run; it
// records the paths it was asked about in probed.
func plCommandRegistry(t *testing.T, home, bin string, timeout time.Duration, probe VersionProbe, executors ...string) *LoginRegistry {
	t.Helper()
	r, err := OpenLoginRegistry(LoginRegistryConfig{
		Root: t.TempDir(), Executors: executors, Home: home, Path: []string{bin}, UID: os.Getuid(),
		Version: probe, VersionTimeout: timeout, Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	return r
}

// plAnswer is the fixed version line of the test probe.
const plAnswer = "claude 9.9.9 (test)"

// plHandle runs one command through the handler and returns the single update it reports.
func plHandle(t *testing.T, c ProviderLoginsCommands, args ports.ProviderLoginsArgs) ports.HostCommandUpdate {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	var got []ports.HostCommandUpdate
	c.Handle(context.Background(), ports.HostCommand{ID: "cmd-1", Kind: ports.CommandProviderLoginsSet, Args: raw}, func(u ports.HostCommandUpdate) {
		got = append(got, u)
	})
	if len(got) != 1 {
		t.Fatalf("updates = %d, want 1", len(got))
	}
	return got[0]
}

// plResult decodes the result of a completed command.
func plResult(t *testing.T, u ports.HostCommandUpdate) ports.ProviderLoginsResult {
	t.Helper()
	var res ports.ProviderLoginsResult
	if err := json.Unmarshal(u.Result, &res); err != nil {
		t.Fatalf("result %q: %v", u.Result, err)
	}
	return res
}

// plCandidateID returns the identifier of the candidate labelled label after a scan.
func plCandidateID(t *testing.T, r *LoginRegistry, executor, label string) string {
	t.Helper()
	r.Scan()
	for _, c := range r.Candidates(executor) {
		if c.Label == label {
			return c.ID
		}
	}
	t.Fatalf("no candidate %s for %s", label, executor)
	return ""
}

// plOwnHome builds the home with a claude-work command and a link claude-work-2 to it.
func plOwnHome(t *testing.T) (home, bin string) {
	t.Helper()
	home, bin = plHome(t)
	plFile(t, filepath.Join(bin, "claude-work"), 0o755)
	if err := os.Symlink("claude-work", filepath.Join(bin, "claude-work-2")); err != nil {
		t.Fatal(err)
	}
	return home, bin
}

// fixedProbe answers every --version run with plAnswer and records the paths.
func fixedProbe(probed *[]string) VersionProbe {
	return func(_ context.Context, path string) (string, error) {
		*probed = append(*probed, path)
		return plAnswer, nil
	}
}

func TestStaleGenerationIsRefusedWithoutChange(t *testing.T) {
	home, bin := plOwnHome(t)
	r := plCommandRegistry(t, home, bin, 0, nil, "claude")
	c := ProviderLoginsCommands{Registry: r, Generation: func() int64 { return 6 }}
	u := plHandle(t, c, ports.ProviderLoginsArgs{Op: ports.ProviderLoginsOpRecheck, OperationID: "op-stale", HostGeneration: 5})
	if u.State != ports.CommandCompleted || u.Reason != "stale_generation" || plResult(t, u).Outcome != providerlogins.OpStaleGeneration {
		t.Fatalf("update = %+v, want a completed refusal for stale_generation", u)
	}
	if got := r.Snapshot().Revision; got != 0 {
		t.Fatalf("revision = %d, want 0", got)
	}
	// The window learns the refusal from the operations the computer reports (IMPL-087 live r3): without the record it waited for nothing.
	if prev, ok := storedOp(r.Snapshot(), "op-stale"); !ok || prev.Outcome != providerlogins.OpStaleGeneration {
		t.Fatalf("recorded = %+v %v, want the stale_generation refusal recorded", prev, ok)
	}
	if ops := r.Report()[0].Ops; len(ops) != 1 || ops[0].OperationID != "op-stale" || ops[0].Outcome != providerlogins.OpStaleGeneration {
		t.Fatalf("reported operations = %+v, want the refusal", ops)
	}
}

func TestStaleRevisionIsNotApplied(t *testing.T) {
	home, bin := plOwnHome(t)
	r := plCommandRegistry(t, home, bin, 0, nil, "claude")
	c := ProviderLoginsCommands{Registry: r, Generation: func() int64 { return 1 }}
	id := r.Logins("claude")[0].ID
	u := plHandle(t, c, ports.ProviderLoginsArgs{Op: ports.ProviderLoginsOpApply, OperationID: "op-rev", HostGeneration: 1, Executor: "claude", ExpectedRevision: 7, Disabled: []string{id}})
	if res := plResult(t, u); res.Outcome != providerlogins.OpStaleRevision || res.Revision != 0 {
		t.Fatalf("result = %+v, want stale_revision at revision 0", res)
	}
	if !r.Logins("claude")[0].Enabled {
		t.Fatal("a stale operation disabled the login")
	}
}

func TestRepeatedOperationReturnsStoredResult(t *testing.T) {
	home, bin := plOwnHome(t)
	r := plCommandRegistry(t, home, bin, 0, nil, "claude")
	c := ProviderLoginsCommands{Registry: r, Generation: func() int64 { return 1 }}
	id := r.Logins("claude")[0].ID
	args := ports.ProviderLoginsArgs{Op: ports.ProviderLoginsOpApply, OperationID: "op-dup", HostGeneration: 1, Executor: "claude", ExpectedRevision: 0, Disabled: []string{id}}
	first := plResult(t, plHandle(t, c, args))
	second := plResult(t, plHandle(t, c, args))
	if first.Outcome != providerlogins.OpApplied || second != first {
		t.Fatalf("first %+v, repeat %+v; want the same applied result", first, second)
	}
	if got := r.Snapshot().Revision; got != 1 {
		t.Fatalf("revision = %d, want 1: a repeat must not apply twice", got)
	}
}

func TestAddCandidateSnapshotsAndProbesTheCopy(t *testing.T) {
	home, bin := plOwnHome(t)
	var probed []string
	r := plCommandRegistry(t, home, bin, 0, fixedProbe(&probed), "claude")
	id := plCandidateID(t, r, "claude", "claude-work-2")
	c := ProviderLoginsCommands{Registry: r, Generation: func() int64 { return 1 }}
	res := plResult(t, plHandle(t, c, ports.ProviderLoginsArgs{Op: ports.ProviderLoginsOpApply, OperationID: "op-add", HostGeneration: 1, Executor: "claude", ExpectedRevision: 0, AddCandidate: id}))
	if res.Outcome != providerlogins.OpApplied || res.Revision != 1 {
		t.Fatalf("result = %+v, want applied at revision 1", res)
	}
	var added providerlogins.Login
	for _, l := range r.Logins("claude") {
		if l.ID == id {
			added = l
		}
	}
	if added.Kind != providerlogins.KindCommand || added.Label != "claude-work-2" || added.Generation != 1 || !added.Enabled {
		t.Fatalf("added login = %+v", added)
	}
	if added.Binding.VersionLine != plAnswer || len(added.Binding.SHA256) != 64 {
		t.Fatalf("binding = %+v, want the version line and a SHA-256", added.Binding)
	}
	if _, ok := r.Snapshot().Health[id]; ok {
		t.Fatal("a new login has a health record; it must start unchecked")
	}
	if len(probed) != 1 || !strings.HasPrefix(probed[0], filepath.Join(filepath.Dir(r.path), "login-snapshots")) {
		t.Fatalf("probe ran on %v; want the private snapshot only", probed)
	}
	info, err := os.Stat(filepath.Dir(probed[0]))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("snapshot directory mode %v, err %v; want 0700", info.Mode().Perm(), err)
	}
}

func TestUnknownCandidateIsRejectedAndRecorded(t *testing.T) {
	home, bin := plOwnHome(t)
	var probed []string
	r := plCommandRegistry(t, home, bin, 0, fixedProbe(&probed), "claude")
	c := ProviderLoginsCommands{Registry: r, Generation: func() int64 { return 1 }}
	args := ports.ProviderLoginsArgs{Op: ports.ProviderLoginsOpApply, OperationID: "op-unknown", HostGeneration: 1, Executor: "claude", ExpectedRevision: 0, AddCandidate: strings.Repeat("f", 32)}
	if res := plResult(t, plHandle(t, c, args)); res.Outcome != providerlogins.OpRejected || res.Revision != 0 {
		t.Fatalf("result = %+v, want rejected at revision 0", res)
	}
	if len(probed) != 0 || len(r.Logins("claude")) != 1 {
		t.Fatalf("an unknown candidate ran a probe or changed the list: probes %v", probed)
	}
	if again := plResult(t, plHandle(t, c, args)); again.Outcome != providerlogins.OpRejected {
		t.Fatalf("repeat = %+v, want the same rejection", again)
	}
}

func TestProbeTimeoutAddsNothingAndDropsTheCopy(t *testing.T) {
	home, bin := plOwnHome(t)
	probe := func(ctx context.Context, _ string) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}
	r := plCommandRegistry(t, home, bin, 50*time.Millisecond, probe, "claude")
	id := plCandidateID(t, r, "claude", "claude-work-2")
	c := ProviderLoginsCommands{Registry: r, Generation: func() int64 { return 1 }}
	u := plHandle(t, c, ports.ProviderLoginsArgs{Op: ports.ProviderLoginsOpApply, OperationID: "op-slow", HostGeneration: 1, Executor: "claude", ExpectedRevision: 0, AddCandidate: id})
	if u.State != ports.CommandFailed || u.Reason != "provider_logins_failed" {
		t.Fatalf("update = %+v, want a failed command", u)
	}
	if len(r.Logins("claude")) != 1 || r.Snapshot().Revision != 0 {
		t.Fatal("a probe that timed out changed the list")
	}
	// The failure is recorded under the operation, so the window says the computer could not add the login (IMPL-087 live r3).
	if prev, ok := storedOp(r.Snapshot(), "op-slow"); !ok || prev.Outcome != providerlogins.OpFailed || prev.Revision != 0 {
		t.Fatalf("recorded = %+v %v, want the failure recorded at revision 0", prev, ok)
	}
	if _, err := os.Stat(r.snapshotDir(id, 1)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the copy of a refused add was kept: %v", err)
	}
}

func TestRecheckMakesTheLoginUncheckedAndRepeats(t *testing.T) {
	home, bin := plOwnHome(t)
	r := plCommandRegistry(t, home, bin, 0, nil, "claude")
	id := r.Logins("claude")[0].ID
	if err := r.Update(func(reg *providerlogins.Registry) error {
		reg.Health[id] = providerlogins.Health{Generation: 1, State: providerlogins.StateReady}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c := ProviderLoginsCommands{Registry: r, Generation: func() int64 { return 1 }}
	args := ports.ProviderLoginsArgs{Op: ports.ProviderLoginsOpRecheck, OperationID: "op-recheck", HostGeneration: 1, LoginID: id}
	if res := plResult(t, plHandle(t, c, args)); res.Outcome != providerlogins.OpApplied || res.Revision != 0 {
		t.Fatalf("recheck result = %+v, want applied at revision 0", res)
	}
	if got := r.Snapshot().Health[id].State; got != providerlogins.StateUnchecked {
		t.Fatalf("health after recheck = %s, want unchecked", got)
	}
	if res := plResult(t, plHandle(t, c, args)); res.Outcome != providerlogins.OpApplied {
		t.Fatalf("repeated recheck = %+v", res)
	}
	unknown := ports.ProviderLoginsArgs{Op: ports.ProviderLoginsOpRecheck, OperationID: "op-recheck-2", HostGeneration: 1, LoginID: strings.Repeat("a", 32)}
	if res := plResult(t, plHandle(t, c, unknown)); res.Outcome != providerlogins.OpRejected {
		t.Fatalf("recheck of an unknown login = %+v, want rejected", res)
	}
}

func TestReportHidesPathsAndMarksAddedCandidates(t *testing.T) {
	home, bin := plOwnHome(t)
	var probed []string
	r := plCommandRegistry(t, home, bin, 0, fixedProbe(&probed), "claude")
	id := plCandidateID(t, r, "claude", "claude-work-2")
	if _, err := r.Apply(context.Background(), providerlogins.Op{OperationID: "op-rep", ExpectedRevision: 0, Executor: "claude"}, &Candidate{ID: id, Executor: "claude", Kind: providerlogins.KindCommand, Label: "claude-work-2", invoked: filepath.Join(bin, "claude-work-2"), target: filepath.Join(bin, "claude-work")}); err != nil {
		t.Fatal(err)
	}
	rep := r.Report()
	if len(rep) != 1 || rep[0].Executor != "claude" || len(rep[0].Items) != 2 {
		t.Fatalf("report = %+v, want claude with two logins", rep)
	}
	for _, c := range rep[0].Candidates {
		if c.ID == id {
			t.Fatal("an added login is still offered as a candidate")
		}
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), home) || strings.Contains(string(raw), bin) {
		t.Fatalf("report carries a path: %s", raw)
	}
}

// IMPL-087 live r3: the program was started with claude-work-2 as its primary command, a link to claude-work. The scan finds claude-work
// and claude-work-2; only claude-work is offered, since claude-work-2 is the primary login itself. A login added from claude-work hides it
// in turn, and the link target is never what is compared: claude-work-2 stays offered while the primary is plain claude.
func TestReportDoesNotOfferTheCommandOfALoginAgain(t *testing.T) {
	labels := func(r *LoginRegistry) []string {
		r.Scan()
		rep := r.Report()
		var out []string
		for _, entry := range rep {
			for _, c := range entry.Candidates {
				out = append(out, c.Label)
			}
		}
		slices.Sort(out)
		return out
	}
	open := func(t *testing.T, home, bin, program string) *LoginRegistry {
		t.Helper()
		var probed []string
		r, err := OpenLoginRegistry(LoginRegistryConfig{
			Root: t.TempDir(), Executors: []string{"claude"}, Home: home, Path: []string{bin}, UID: os.Getuid(),
			Programs: map[string]string{"claude": filepath.Base(program)}, ProgramPaths: map[string]string{"claude": program},
			Version: fixedProbe(&probed), Log: slog.New(slog.DiscardHandler),
		})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	t.Run("primary by bare name", func(t *testing.T) {
		home, bin := plOwnHome(t)
		if got := labels(open(t, home, bin, "claude-work-2")); !slices.Equal(got, []string{"claude-work"}) {
			t.Fatalf("candidates = %v, want only claude-work", got)
		}
	})
	t.Run("primary by absolute path", func(t *testing.T) {
		home, bin := plOwnHome(t)
		if got := labels(open(t, home, bin, filepath.Join(bin, "claude-work-2"))); !slices.Equal(got, []string{"claude-work"}) {
			t.Fatalf("candidates = %v, want only claude-work", got)
		}
	})
	t.Run("primary is another program", func(t *testing.T) {
		home, bin := plOwnHome(t)
		if got := labels(open(t, home, bin, "claude")); !slices.Equal(got, []string{"claude-work", "claude-work-2"}) {
			t.Fatalf("candidates = %v, want both commands", got)
		}
	})
	t.Run("added command and primary", func(t *testing.T) {
		home, bin := plOwnHome(t)
		r := open(t, home, bin, "claude-work-2")
		// A login added from claude-work under another candidate identifier (an older salt) still hides the command it was added from.
		if err := r.Update(func(reg *providerlogins.Registry) error {
			reg.Logins = append(reg.Logins, providerlogins.Login{ID: liveLoginB, Executor: "claude", Kind: providerlogins.KindCommand, Label: "claude-work", Generation: 1, Enabled: true, Binding: providerlogins.Binding{InvokedPath: filepath.Join(bin, "claude-work")}})
			reg.Revision++
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if got := labels(r); len(got) != 0 {
			t.Fatalf("candidates = %v, want none", got)
		}
	})
}

func TestConfirmBumpsGenerationAndUnchecks(t *testing.T) {
	home, bin := plOwnHome(t)
	var probed []string
	r := plCommandRegistry(t, home, bin, 0, fixedProbe(&probed), "claude")
	id := plCandidateID(t, r, "claude", "claude-work-2")
	if _, err := r.Apply(context.Background(), providerlogins.Op{OperationID: "op-conf", ExpectedRevision: 0, Executor: "claude"}, &Candidate{ID: id, Executor: "claude", Kind: providerlogins.KindCommand, Label: "claude-work-2", invoked: filepath.Join(bin, "claude-work-2"), target: filepath.Join(bin, "claude-work")}); err != nil {
		t.Fatal(err)
	}
	if err := r.Update(func(reg *providerlogins.Registry) error {
		reg.Health[id] = providerlogins.Health{Generation: 1, State: providerlogins.StateReady}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	l, err := r.Confirm(context.Background(), id)
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if l.Generation != 2 || r.Snapshot().Revision != 2 {
		t.Fatalf("after confirm generation %d revision %d, want 2 and 2", l.Generation, r.Snapshot().Revision)
	}
	if got := r.Snapshot().Health[id].State; got != providerlogins.StateReady {
		// The record of generation 1 stays in the file; the domain reads it as unchecked under generation 2.
		t.Logf("health record kept as %s", got)
	}
	if len(probed) != 2 {
		t.Fatalf("probes = %d, want the add and the confirm", len(probed))
	}
	rep := r.Report()
	if rep[0].Items[1].State != string(providerlogins.StateUnchecked) {
		t.Fatalf("state after confirm = %s, want unchecked", rep[0].Items[1].State)
	}
}

// plRecorder records the kinds of the commands it serves, under its name.
type plRecorder struct {
	served *[]string
	name   string
}

// Handle implements [ports.CommandHandler] by recording the command.
func (p plRecorder) Handle(_ context.Context, cmd ports.HostCommand, _ func(ports.HostCommandUpdate)) {
	*p.served = append(*p.served, p.name+":"+cmd.Kind)
}

func TestCommandRouterSendsProviderLoginsToLogins(t *testing.T) {
	var served []string
	router := CommandRouter{Default: plRecorder{&served, "default"}, Logins: plRecorder{&served, "logins"}}
	noop := func(ports.HostCommandUpdate) {}
	router.Handle(context.Background(), ports.HostCommand{Kind: ports.CommandProviderLoginsSet}, noop)
	router.Handle(context.Background(), ports.HostCommand{Kind: "unknown_kind"}, noop)
	want := []string{"logins:provider_logins_set", "default:unknown_kind"}
	if strings.Join(served, ",") != strings.Join(want, ",") {
		t.Fatalf("served = %v, want %v", served, want)
	}
	bare := CommandRouter{Default: plRecorder{&served, "default"}}
	served = served[:0]
	bare.Handle(context.Background(), ports.HostCommand{Kind: ports.CommandProviderLoginsSet}, noop)
	if strings.Join(served, ",") != "default:provider_logins_set" {
		t.Fatalf("without a logins handler the command went to %v, want the default", served)
	}
}

// TestLoginReportNeedsASuccess proves that eligibility alone, including
// release from a timeout hold, is never announced as a successful sign-in.
func TestLoginReportNeedsASuccess(t *testing.T) {
	home, bin := plOwnHome(t)
	reg := plCommandRegistry(t, home, bin, 0, nil, "claude")
	login := reg.Logins("claude")[0]
	now := time.Now().UTC().Truncate(time.Microsecond)
	outcome := func(id string, kind providerlogins.OutcomeKind, at time.Time) {
		t.Helper()
		if err := reg.Update(func(r *providerlogins.Registry) error {
			next, ok := providerlogins.ApplyOutcome(*r, login.ID, login.Generation, id, providerlogins.Outcome{Kind: kind}, at)
			if !ok {
				t.Fatalf("outcome %s was refused", id)
			}
			*r = next
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	proof := func() time.Time { t.Helper(); return reg.Report()[0].Items[0].VerifiedAt }
	if !proof().IsZero() {
		t.Fatal("initial eligibility is not verification")
	}
	outcome("failure", providerlogins.OutcomeNeedsLogin, now.Add(-4*time.Hour))
	if _, err := reg.Recheck("new-trial", login.ID); err != nil {
		t.Fatal(err)
	}
	if got := reg.Report()[0].Items[0]; !got.VerifiedAt.IsZero() || got.State != "unchecked" {
		t.Fatal("recheck implied a success")
	}
	for i, attempt := range []string{"timeout-1", "timeout-2", "timeout-3"} {
		outcome(attempt, providerlogins.OutcomeTimeout, now.Add(-3*time.Hour+time.Duration(i)*time.Minute))
	}
	if got := reg.Report()[0].Items[0]; got.State != "ready" || !got.VerifiedAt.IsZero() {
		t.Fatal("elapsed hold implied a success")
	}
	outcome("completed", providerlogins.OutcomeSuccess, now.Add(-time.Hour))
	if !proof().Equal(now.Add(-time.Hour)) {
		t.Fatal("successful use was not reported")
	}
	outcome("initial skew", providerlogins.OutcomeSuccess, now.Add(-time.Hour+time.Second))
	if !proof().Equal(now.Add(-time.Hour)) {
		t.Fatal("a second immediate report moved the proof")
	}
	outcome("clear proof", providerlogins.OutcomeSuccess, now.Add(-2*time.Minute))
	outcome("continued", providerlogins.OutcomeSuccess, now.Add(-time.Minute))
	if !proof().Equal(now.Add(-2 * time.Minute)) {
		t.Fatal("continued use kept waking the messenger")
	}
	outcome("signed-out", providerlogins.OutcomeNeedsLogin, now)
	if !proof().IsZero() {
		t.Fatal("sign-out did not invalidate earlier proof")
	}
}
