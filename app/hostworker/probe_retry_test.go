package hostworker

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

func (f *workFixture) folderCaps() []string { return f.w.workCapsOf("codex").caps }

// A folder probe that broke off is made again on a personal computer: a server that stood still at the start keeps its Work.
func TestAFolderProbeThatBrokeOffIsMadeAgain(t *testing.T) {
	t.Parallel()
	f := newWorkFixture(t)
	f.w.cfg.Personal = true
	f.w.withdrawWork("codex") // as at the start of the program
	failure := errors.New("the CLI did not start in time")
	f.exec.probeErr.Store(&failure)
	f.w.Probe(t.Context())
	if len(f.folderCaps()) != 0 || !f.w.owesProbes() {
		t.Fatalf("after a probe that broke off: %v, owed %t", f.folderCaps(), f.w.owesProbes())
	}
	f.exec.probeErr.Store(nil)
	if !f.w.retryBrokenOff(t.Context()) {
		t.Fatal("nothing was made again")
	}
	if caps := f.folderCaps(); !slices.Contains(caps, workbridgev1.CapabilityWorkspaceRead) || !slices.Contains(caps, workbridgev1.CapabilityWorkspaceWrite) || f.w.owesProbes() {
		t.Fatalf("the folder abilities did not come back: %v", caps)
	}
	probes := f.exec.probes.Load()
	if f.w.retryBrokenOff(t.Context()) || f.exec.probes.Load() != probes {
		t.Fatal("a probe that gave its answer was made again")
	}
}

// A sandbox that refused the profile is a verdict; the log names what failed.
func TestARefusedFolderProfileIsNotAskedAgain(t *testing.T) {
	t.Parallel()
	f := newWorkFixture(t)
	f.w.cfg.Personal = true
	f.exec.passWrite = false
	f.w.Probe(t.Context())
	if f.w.owesProbes() {
		t.Fatal("a refused profile is owed again")
	}
	if caps := f.folderCaps(); !slices.Equal(caps, []string{workbridgev1.CapabilityWorkspaceRead}) {
		t.Fatalf("the mode that passed: %v", caps)
	}
}

// A changed binary loses what it earned and earns it again by a probe of its own.
func TestAChangedBinaryEarnsItsFolderAgain(t *testing.T) {
	t.Parallel()
	f := newWorkFixture(t)
	f.w.cfg.Personal = true
	f.exec.digest = "d2"
	if _, _, code := f.run(t); code != codeCapabilityMissing {
		t.Fatalf("a turn on another binary: %q", code)
	}
	f.w.probeSome(t.Context(), "codex")
	if !f.w.retryBrokenOff(t.Context()) || len(f.folderCaps()) != 2 || f.w.workCapsOf("codex").digest != "d2" {
		t.Fatalf("the new binary earned %v on %s", f.folderCaps(), f.w.workCapsOf("codex").digest)
	}
}

// Only the mode that broke off is asked again. One that passed keeps its place and one that refused stays refused, whatever a second look
// would say, so the announced abilities do not come and go.
func TestOnlyTheModeThatBrokeOffIsAskedAgain(t *testing.T) {
	t.Parallel()
	late := errors.New("the CLI did not start in time")
	for name, tc := range map[string]struct {
		readPasses bool
		want       []string
	}{
		"the other mode passed":  {true, []string{workbridgev1.CapabilityWorkspaceRead, workbridgev1.CapabilityWorkspaceWrite}},
		"the other mode refused": {false, []string{workbridgev1.CapabilityWorkspaceWrite}},
	} {
		f := newWorkFixture(t)
		f.w.cfg.Personal = true
		f.w.withdrawWork("codex")
		f.exec.passRead = tc.readPasses
		f.exec.onProbe = func(mode string) error { return map[string]error{workbridgev1.WorkspaceWrite: late}[mode] }
		f.w.Probe(t.Context())
		var asked []string
		f.exec.passRead = true
		f.exec.onProbe = func(mode string) error {
			asked = append(asked, mode)
			return map[string]error{workbridgev1.WorkspaceRead: late}[mode]
		}
		f.w.retryBrokenOff(t.Context())
		if got := f.folderCaps(); !slices.Equal(got, tc.want) || !slices.Equal(asked, []string{workbridgev1.WorkspaceWrite}) || f.w.owesProbes() {
			t.Errorf("%s: earned %v, asked %v, owed %t", name, got, asked, f.w.owesProbes())
		}
	}
}

// A registration whose probe broke off takes nothing from a binary that proved itself before.
func TestABrokenOffProbeTakesNothingFromTheSameBinary(t *testing.T) {
	t.Parallel()
	f := newWorkFixture(t)
	f.w.cfg.Personal = true
	f.exec.onProbe = func(string) error { return errors.New("the computer stood still") }
	f.w.Probe(t.Context())
	if len(f.folderCaps()) != 2 || !f.w.owesProbes() {
		t.Fatalf("the same binary: %v, owed %t", f.folderCaps(), f.w.owesProbes())
	}
	f.exec.digest = "d2"
	f.w.Probe(t.Context())
	if len(f.folderCaps()) != 0 || !f.w.owesProbes() {
		t.Fatalf("another binary inherited %v", f.folderCaps())
	}
}

// A binary that takes the place of the one under probe does not get its result, and is probed itself.
func TestAReplacedBinaryIsProbedItself(t *testing.T) {
	t.Parallel()
	f := newWorkFixture(t)
	f.w.cfg.Personal = true
	f.w.withdrawWork("codex")
	// The CLI replaced itself between two probes: the retry looks first and probes what is there now.
	f.exec.digest = "d2"
	f.exec.onProbe = func(mode string) error {
		if mode == workbridgev1.WorkspaceWrite && f.exec.digest == "d2" {
			// It is replaced once more while its folder is probed, and an ordinary turn takes the new one.
			f.exec.digest = "d3"
			f.w.refreshProbe(t.Context(), "codex", f.current())
		}
		return nil
	}
	f.w.retryBrokenOff(t.Context())
	if len(f.folderCaps()) != 0 || !f.w.owesProbes() {
		t.Fatalf("the result of a binary that is gone was kept: %v, owed %t", f.folderCaps(), f.w.owesProbes())
	}
	f.w.retryBrokenOff(t.Context())
	if st := f.w.workCapsOf("codex"); st.digest != "d3" || len(st.caps) != 2 || f.w.owesProbes() {
		t.Fatalf("the new binary: %+v, owed %t", st, f.w.owesProbes())
	}
}

// A launcher stays the same file when the program behind it is updated: only the version moves. One turn is refused, and the next one runs.
func TestAProgramReplacedBehindItsLauncherIsProbedAgain(t *testing.T) {
	t.Parallel()
	f := newWorkFixture(t)
	f.w.cfg.Personal = true
	f.exec.version = "0.167.0"
	if _, _, code := f.run(t); code != codeCapabilityMissing || !f.w.owesProbes() {
		t.Fatalf("a turn on another version: %q, owed %t", code, f.w.owesProbes())
	}
	f.w.retryBrokenOff(t.Context())
	if st := f.w.workCapsOf("codex"); st.version != "0.167.0" || len(st.caps) != 2 {
		t.Fatalf("earned on %q: %v", st.version, st.caps)
	}
	_, pin, code := f.run(t)
	if code != "" {
		t.Fatalf("the next turn: %q", code)
	}
	pin.Close()
}

// Another login that is announced while a folder is probed has a binary of its own: the result is not taken for it.
func TestAProbeOfAnotherLoginIsNotKept(t *testing.T) {
	t.Parallel()
	f := newWorkFixture(t)
	f.w.cfg.Personal = true
	f.w.withdrawWork("codex")
	f.w.setAnnouncedLogin("codex", "a#1")
	base := f.w.probeBaseOf("codex")
	f.w.setAnnouncedLogin("codex", "b#1")
	if got := f.w.workProbeAt(t.Context(), "codex", f.exec, f.current(), base, workProbes()); got != nil || len(f.folderCaps()) != 0 || !f.w.owesProbes() {
		t.Fatalf("kept %v, owed %t", f.folderCaps(), f.w.owesProbes())
	}
}

// A check that broke off just now does not wait for another one that has failed for hours.
func TestANewDebtDoesNotWaitForAnOldOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newWorkFixture(t)
		f.w.cfg.Personal, f.w.newDebt, f.w.ready = true, make(chan struct{}, 1), make(chan struct{})
		close(f.w.ready)
		f.exec.onProbe = func(string) error { return errors.New("the sandbox does not start here") }
		f.w.withdrawWork("codex")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go f.w.RetryProbes(ctx, ProbePause)
		time.Sleep(5 * time.Hour)
		tried := f.exec.probes.Load()
		time.Sleep(30*time.Minute + time.Second) // in the middle of an hour of waiting
		f.w.mu.Lock()
		f.w.owesWorkProbes("claude", workProbes())
		f.w.mu.Unlock()
		time.Sleep(ProbePause(0) + time.Second)
		synctest.Wait()
		if got := f.exec.probes.Load(); got != tried+2 {
			t.Fatalf("%d probes a minute after the new debt", got-tried)
		}
	})
}

// A computer without Work owes nothing, however often it is probed.
func TestAComputerWithoutWorkOwesNoFolderProbe(t *testing.T) {
	t.Parallel()
	f := newWorkFixture(t)
	f.w.cfg.Personal, f.w.cfg.Work = true, nil
	f.w.Probe(context.Background())
	if f.w.owesProbes() {
		t.Fatal("a folder probe is owed where there is no Work")
	}
}

func TestCanaryNamesAreTheProgramsOwnWords(t *testing.T) {
	t.Parallel()
	f := newWorkFixture(t)
	f.exec.passRead = false
	report, err := f.exec.ProbeWorkspace(t.Context(), "", "read", nil)
	if err != nil || canaryNames(report) != "c" || strings.Contains(canaryNames(report), "want") {
		t.Fatalf("%q, %v", canaryNames(report), err)
	}
}
