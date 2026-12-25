package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport/clisupporttest"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/claudecli"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// ownerCLI is a supported version the owner installed; copyCLI is the newer one of the computer's own copy.
var (
	ownerCLI = clisupport.ClaudeFrom
	copyCLI  = clisupporttest.NextPatch(ownerCLI)
)

// fakeClaude writes an executable that answers `--version` like Claude Code of the given version.
func fakeClaude(t *testing.T, dir, version string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "claude")
	body := "#!/bin/sh\nprintf '%s\\n' '" + version + " (Claude Code)'\n"
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// ownCopyFixture is a computer whose own copy of Claude is planned but not installed, with the owner's CLI on PATH when
// ownerVersion is not empty.
type ownCopyFixture struct {
	own      string
	runner   processRunner
	fallback *cliFallbacks
}

func newOwnCopyFixture(t *testing.T, ownerVersion string) ownCopyFixture {
	t.Helper()
	pathDir := t.TempDir()
	if ownerVersion != "" {
		fakeClaude(t, pathDir, ownerVersion)
	}
	t.Setenv("PATH", pathDir+":/usr/bin:/bin")
	f := ownCopyFixture{own: filepath.Join(t.TempDir(), "cli", "claude", copyCLI, "claude"), fallback: newCLIFallbacks()}
	f.fallback.arm(clisupport.Claude, "claude", f.own)
	f.runner = processRunner{cli: f.fallback}
	return f
}

// install puts the checked copy where it was planned.
func (f ownCopyFixture) install(t *testing.T, version string) {
	t.Helper()
	fakeClaude(t, filepath.Dir(f.own), version)
}

func (f ownCopyFixture) probe(t *testing.T) (version, blocked string, err error) {
	t.Helper()
	caps, err := claudecli.New(claudecli.Config{Bin: f.own, Runner: f.runner, OwnLogin: true}).Probe(t.Context())
	return caps.CLIVersion, caps.Blocked, err
}

// D-181 item 1-2: no own copy, the owner's CLI is in the supported range: the turns run it, the report says so in words, and the
// report is one the Orchestrator accepts.
func TestOwnersCLIRunsTheTurnsWhileTheCopyIsNotInstalled(t *testing.T) {
	f := newOwnCopyFixture(t, ownerCLI)
	bin, err := f.runner.Resolve(f.own)
	if err != nil || filepath.Base(bin.Path) != "claude" || bin.Path == f.own {
		t.Fatalf("the turn runs %q (%v), want the owner's CLI", bin.Path, err)
	}
	version, blocked, err := f.probe(t)
	if err != nil || blocked != "" || version != ownerCLI {
		t.Fatalf("probe: version %q blocked %q err %v", version, blocked, err)
	}
	if got := f.fallback.Using(clisupport.Claude); got != ownerCLI {
		t.Fatalf("Using = %q", got)
	}
	book := &cliCopyBook{}
	book.withOwnCLI(f.fallback.Using)
	book.set(clisupport.CopyStatus{Executor: clisupport.Claude, Version: clisupport.Install(clisupport.Claude), Reason: "Своя копия CLI устанавливается в фоне."})
	snapshot := book.snapshot()
	if len(snapshot) != 1 || !strings.HasPrefix(snapshot[0].Reason, "Временно используется установленный на компьютере CLI версии "+ownerCLI+", своя копия ещё ставится.") || !clisupport.ValidCopies(snapshot) {
		t.Fatalf("report: %+v", snapshot)
	}
}

// The same moment as the provider's status that the owner reads: announced, ready and named as temporary; a failed install keeps
// the owner's CLI and says so.
func TestTheProviderStatusNamesTheOwnersCLIAndTheInstall(t *testing.T) {
	f := newOwnCopyFixture(t, ownerCLI)
	now := time.Now()
	for _, failed := range []bool{false, true} {
		issues := hostworker.NewProviderIssues().WithOwnCLI(f.fallback.Using)
		issues.InstallStarted(clisupport.Claude)
		if failed {
			issues.InstallFailed(clisupport.Claude, clisupport.CauseOther)
		}
		program := issues.Program(func() *ports.ProgramStatus { return &ports.ProgramStatus{State: "current"} })()
		if len(program.Providers) != 1 || program.Providers[0].Using != ownerCLI || !clisupport.ValidIssues(program.Providers) {
			t.Fatalf("failed=%v: providers %+v", failed, program.Providers)
		}
		model := clisupport.Evaluate(clisupport.ComputerFacts{State: "active", HostState: "active", LastSeenAt: &now, Executors: []string{clisupport.Claude}, Announced: []string{clisupport.Claude}, Issues: program.Providers, Consented: true, Now: now})
		if model.Step != clisupport.StepReady || len(model.Providers) != 1 {
			t.Fatalf("failed=%v: %+v", failed, model)
		}
		if p := model.Providers[0]; p.State != clisupport.ProviderReady || p.Using != ownerCLI || p.OwnCopyFailed != failed {
			t.Fatalf("failed=%v: provider %+v", failed, p)
		}
	}
}

// D-181 item 3: a version outside the range is refused, with the reason in words; nothing runs.
func TestOwnersCLIOutsideTheRangeIsRefused(t *testing.T) {
	for _, version := range []string{"2.1.100", "3.0.0", ownerCLI + "-beta.1"} {
		f := newOwnCopyFixture(t, version)
		if _, err := f.runner.Resolve(f.own); err == nil {
			t.Fatalf("%s runs", version)
		}
		if _, _, err := f.probe(t); err == nil {
			t.Fatalf("%s is announced", version)
		}
		if got := f.fallback.Using(clisupport.Claude); got != "" {
			t.Fatalf("%s: Using = %q", version, got)
		}
	}
	f := newOwnCopyFixture(t, "2.1.100")
	if _, err := f.runner.Resolve(f.own); err == nil || !strings.Contains(err.Error(), "обновите claude") {
		t.Fatalf("the refusal does not say why: %v", err)
	}
}

// D-181 item 2: the moment the copy is installed the next turn runs it, and the report stops saying «temporarily».
func TestTheNextTurnRunsTheCopyOnceItIsInstalled(t *testing.T) {
	f := newOwnCopyFixture(t, ownerCLI)
	if v, _, err := f.probe(t); err != nil || v != ownerCLI {
		t.Fatalf("before the install: %q %v", v, err)
	}
	f.install(t, copyCLI)
	bin, err := f.runner.Resolve(f.own)
	if err != nil || bin.Path != resolvedPath(t, f.own) {
		t.Fatalf("after the install the turn runs %q (%v), want the copy %q", bin.Path, err, f.own)
	}
	if v, _, err := f.probe(t); err != nil || v != copyCLI {
		t.Fatalf("after the install: %q %v", v, err)
	}
	if got := f.fallback.Using(clisupport.Claude); got != "" {
		t.Fatalf("Using = %q after the install", got)
	}
}

// Without a CLI of the owner nothing changes: the planned path is looked up as before and is not found.
func TestWithoutAnOwnersCLIThePlannedPathFailsAsBefore(t *testing.T) {
	f := newOwnCopyFixture(t, "")
	if _, err := f.runner.Resolve(f.own); err == nil || strings.Contains(err.Error(), "обновите") {
		t.Fatalf("resolve: %v", err)
	}
	if got := f.fallback.Using(clisupport.Claude); got != "" {
		t.Fatalf("Using = %q", got)
	}
	// A path that is not planned is never replaced, and a runner without stand-ins is the plain one.
	other := filepath.Join(t.TempDir(), "claude")
	if path, digest, err := f.fallback.resolve(other); path != other || digest != "" || err != nil {
		t.Fatalf("an unplanned path changed: %q %v", path, err)
	}
	if _, err := (processRunner{}).Resolve(f.own); err == nil {
		t.Fatal("a plain runner found a missing copy")
	}
}

// The Work sessions start the executable of the moment: the owner's CLI, then the copy, and nothing for a version outside the range.
func TestWorkSessionLauncherFollowsTheStandIn(t *testing.T) {
	f := newOwnCopyFixture(t, ownerCLI)
	l := fallbackLauncher{worksession.Launcher{Claude: f.own}, f.fallback, "", f.own}
	if got := l.current().launcher.Claude; got == f.own || filepath.Base(got) != "claude" {
		t.Fatalf("launcher runs %q while the copy is missing", got)
	}
	f.install(t, copyCLI)
	if got := l.current().launcher.Claude; got != f.own {
		t.Fatalf("launcher runs %q after the install", got)
	}
	g := newOwnCopyFixture(t, "2.1.100")
	refused := fallbackLauncher{worksession.Launcher{Claude: g.own}, g.fallback, "", g.own}
	if got := refused.current().launcher.Claude; got != "" {
		t.Fatalf("an unsupported CLI is launched: %q", got)
	}
}

// resolvedPath is path with its links followed, the form the runner reports.
func resolvedPath(t *testing.T, path string) string {
	t.Helper()
	out, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The version belongs to the content of the file that runs, not to its path, size and time (review of D-181): a CLI replaced by
// another of the same size and time, after it was checked, is checked again and refused when it is outside the range.
func TestReplacedOwnersCLIOfTheSameSizeAndTimeIsCheckedAgain(t *testing.T) {
	f := newOwnCopyFixture(t, ownerCLI)
	if _, err := f.runner.Resolve(f.own); err != nil {
		t.Fatal(err)
	}
	path, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	fakeClaude(t, filepath.Dir(path), "2.1.100")
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Stat(path); err != nil || after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
		t.Fatalf("the fixture does not keep the size and the time: %v", err)
	}
	if _, err := f.runner.Resolve(f.own); err == nil || !strings.Contains(err.Error(), "обновите claude") {
		t.Fatalf("the replaced CLI runs: %v", err)
	}
	if _, _, err := f.probe(t); err == nil {
		t.Fatal("the replaced CLI is announced")
	}
	if got := f.fallback.Using(clisupport.Claude); got != "" {
		t.Fatalf("Using = %q for the replaced CLI", got)
	}
}

// A link is followed once: what runs is the real file that was checked, and a link switched to another file is checked again.
func TestOwnersCLILinkIsFollowedOnceAndSwitchingItIsChecked(t *testing.T) {
	good, bad := t.TempDir(), t.TempDir()
	goodPath, badPath := fakeClaude(t, good, ownerCLI), fakeClaude(t, bad, "2.1.100")
	when := time.Now().Add(-time.Hour)
	for _, p := range []string{goodPath, badPath} {
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
	}
	bin := t.TempDir()
	link := filepath.Join(bin, "claude")
	if err := os.Symlink(goodPath, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	own := filepath.Join(t.TempDir(), "cli", "claude", copyCLI, "claude")
	fallback := newCLIFallbacks()
	fallback.arm(clisupport.Claude, "claude", own)
	pinned, err := fallback.choose(own)
	if err != nil || pinned.path != resolvedPath(t, goodPath) || pinned.version != ownerCLI || !strings.HasPrefix(pinned.digest, "sha256:") {
		t.Fatalf("pinned %+v, %v: want the real file of the link", pinned, err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(badPath, link); err != nil {
		t.Fatal(err)
	}
	if _, err := fallback.choose(own); err == nil {
		t.Fatal("the link switched to a CLI outside the range still runs")
	}
}

// The file that was checked is the file that runs: a CLI that changes between the check and the start is not run, and the next call
// checks it again.
func TestOwnersCLIChangedWhileItWasCheckedIsNotRun(t *testing.T) {
	f := newOwnCopyFixture(t, ownerCLI)
	path, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	read := f.fallback.read
	swapped := false
	f.fallback.read = func(ctx context.Context, executor, p string) (string, error) {
		version, err := read(ctx, executor, p)
		if !swapped {
			swapped = true
			fakeClaude(t, filepath.Dir(path), "2.1.100")
		}
		return version, err
	}
	if _, err := f.runner.Resolve(f.own); err == nil || !strings.Contains(err.Error(), "changed while it was checked") {
		t.Fatalf("the CLI changed under the check runs: %v", err)
	}
	if _, err := f.runner.Resolve(f.own); err == nil || !strings.Contains(err.Error(), "обновите claude") {
		t.Fatalf("the next call does not check it again: %v", err)
	}
}

// D-181 review round 2: a session start checks the file it chose again right before it starts. A file that is the same is run with the
// version chosen with it; a changed one is read again, and refused outside the range.
func TestInteractiveStartChecksTheChosenCLIAgain(t *testing.T) {
	f := newOwnCopyFixture(t, ownerCLI)
	l := fallbackLauncher{worksession.Launcher{Claude: f.own}, f.fallback, "", f.own}
	sel := l.current()
	launch, err := l.done(sel, "claude", ports.InteractiveLaunch{}, nil)
	if err != nil || launch.CLIVersion != ownerCLI || launch.Verify == nil {
		t.Fatalf("launch %+v, %v: want the chosen version and a check before the start", launch, err)
	}
	if version, err := launch.Verify(); err != nil || version != ownerCLI {
		t.Fatalf("the same file: %q, %v", version, err)
	}
	path, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	fakeClaude(t, filepath.Dir(path), clisupporttest.NextPatch(copyCLI))
	if version, err := launch.Verify(); err != nil || version != clisupporttest.NextPatch(copyCLI) {
		t.Fatalf("the changed file inside the range: %q, %v", version, err)
	}
	fakeClaude(t, filepath.Dir(path), "2.1.100")
	if _, err := launch.Verify(); err == nil || !strings.Contains(err.Error(), "обновите claude") {
		t.Fatalf("the replaced file outside the range starts: %v", err)
	}
}

// The version of a session comes from the same choice as its executable: once the own copy is installed the launch names the copy's
// version, with no check (nothing of the owner's is run).
func TestInteractiveStartNamesTheVersionOfTheCopyWhenItIsInstalled(t *testing.T) {
	f := newOwnCopyFixture(t, ownerCLI)
	f.install(t, copyCLI)
	l := fallbackLauncher{worksession.Launcher{Claude: f.own}, f.fallback, "", f.own}
	launch, err := l.done(l.current(), "claude", ports.InteractiveLaunch{}, nil)
	if err != nil || launch.CLIVersion != copyCLI || launch.Verify != nil {
		t.Fatalf("launch %+v, %v", launch, err)
	}
}
