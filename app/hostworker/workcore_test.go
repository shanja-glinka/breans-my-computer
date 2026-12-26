package hostworker_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// coreState is the work core state a test switches while the worker runs.
type coreState struct{ enabled, live, imageOutput atomic.Bool }

func (s *coreState) get() hostworker.WorkCoreState {
	return hostworker.WorkCoreState{Enabled: s.enabled.Load(), Live: s.live.Load(), ImageOutput: s.imageOutput.Load()}
}

type executorWithFeatures struct {
	*cli
	features []string
}

func (e executorWithFeatures) Probe(ctx context.Context) (ports.Capabilities, error) {
	caps, err := e.cli.Probe(ctx)
	caps.Features = slices.Clone(e.features)
	return caps, err
}

// workCoreFeatures returns the features the last registration announced for codex.
func (l *pollingLink) workCoreFeatures(t *testing.T) []string {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.registrations) == 0 {
		t.Fatal("no registration")
	}
	var features []string
	for _, e := range l.registrations[len(l.registrations)-1].Executors {
		if e.Executor == "codex" {
			if err := json.Unmarshal(e.Capabilities, &features); err != nil {
				t.Fatalf("capabilities: %v", err)
			}
		}
	}
	return features
}

func (l *pollingLink) registrationCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.registrations)
}

func newWorkCoreWorker(t *testing.T, state func() hostworker.WorkCoreState) (*pollingLink, *hostworker.Worker) {
	return newWorkCoreWorkerWithExecutor(t, state, &cli{digest: "d1"})
}

func newWorkCoreWorkerWithExecutor(t *testing.T, state func() hostworker.WorkCoreState, executor ports.CLIExecutor) (*pollingLink, *hostworker.Worker) {
	t.Helper()
	l := &pollingLink{}
	cfg := hostworker.Config{
		HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Backoff: time.Millisecond, Executors: map[string]ports.CLIExecutor{"codex": executor},
		WorkCoreWatch: 5 * time.Millisecond,
	}
	if state != nil {
		cfg.WorkCore = state
	}
	return l, hostworker.New(l, cfg, slog.New(slog.DiscardHandler))
}

func waitUntilTrue(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// TestAHostWithoutWorkTurnedOnAnnouncesNoWorkCoreMarker: a host that does not report a work core state (Work off, or a
// host that predates the core) announces neither marker, and the marker is no grantable capability.
func TestAHostWithoutWorkTurnedOnAnnouncesNoWorkCoreMarker(t *testing.T) {
	t.Parallel()
	l, w := newWorkCoreWorker(t, nil)
	if err := w.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	features := l.workCoreFeatures(t)
	for _, marker := range []string{workbridgev1.CapabilityWorkCore, workbridgev1.CapabilityWorkCoreEnabled} {
		if slices.Contains(features, marker) {
			t.Errorf("features %v announce %s", features, marker)
		}
	}
	if !slices.Contains(features, workbridgev1.CapabilityWorkAuthorV1) {
		t.Errorf("features %v lost work_author_v1", features)
	}
}

// TestAHostAnnouncesTheWorkCoreOnlyWhileItRunsAndTakesItBack: Work turned on without a running core announces the enabled
// marker alone; the live marker follows the core when it starts and is taken back, by a new registration, when it stops
// or fails its check; Work turned off takes both back. The Orchestrator keeps both markers and no role can name them.
func TestAHostAnnouncesTheWorkCoreOnlyWhileItRunsAndTakesItBack(t *testing.T) {
	t.Parallel()
	state := &coreState{}
	state.enabled.Store(true)
	l, w := newWorkCoreWorker(t, state.get)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := runWorker(ctx, w)
	waitReady(t, w)
	core, enabled := workbridgev1.CapabilityWorkCore, workbridgev1.CapabilityWorkCoreEnabled
	if got := l.workCoreFeatures(t); !slices.Contains(got, enabled) || slices.Contains(got, core) {
		t.Fatalf("Work on, core not running: announced %v, want the enabled marker alone", got)
	}
	state.live.Store(true)
	waitUntilTrue(t, "the live marker", func() bool { return slices.Contains(l.workCoreFeatures(t), core) })
	if got := orch.AnnouncedCapabilities(l.workCoreFeatures(t)); !slices.Contains(got, core) || !slices.Contains(got, enabled) {
		t.Fatalf("the Orchestrator keeps %v, want both markers", got)
	}
	state.live.Store(false)
	waitUntilTrue(t, "the live marker taken back", func() bool { return !slices.Contains(l.workCoreFeatures(t), core) })
	if got := l.workCoreFeatures(t); !slices.Contains(got, enabled) {
		t.Fatalf("the core stopped: announced %v, want the enabled marker kept", got)
	}
	state.live.Store(true)
	waitUntilTrue(t, "the live marker again", func() bool { return slices.Contains(l.workCoreFeatures(t), core) })
	state.enabled.Store(false) // a live core without Work turned on is not announced
	waitUntilTrue(t, "both markers taken back", func() bool {
		got := l.workCoreFeatures(t)
		return !slices.Contains(got, core) && !slices.Contains(got, enabled)
	})
	n := l.registrationCount()
	time.Sleep(60 * time.Millisecond)
	if after := l.registrationCount(); after != n {
		t.Fatalf("an unchanged state sent %d more registrations", after-n)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run: %v", err)
	}
}

// TestAHostAnnouncesTheFolderExchangeWhileTheCoreIsLive (IMPL-070, D-127): work_folder_ui_v1 goes with the live work core and
// is taken back with it; work_folder_dialog_v1 only on a desktop that can open a dialog (macOS).
func TestAHostAnnouncesTheFolderExchangeWhileTheCoreIsLive(t *testing.T) {
	t.Parallel()
	state := &coreState{}
	state.enabled.Store(true)
	l, w := newWorkCoreWorker(t, state.get)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := runWorker(ctx, w)
	waitReady(t, w)
	ui, dialog := workbridgev1.CapabilityWorkFolderUIV1, workbridgev1.CapabilityWorkFolderDialogV1
	brief := workbridgev1.CapabilityWorkProjectBriefV1
	if got := l.workCoreFeatures(t); slices.Contains(got, ui) || slices.Contains(got, dialog) || slices.Contains(got, brief) {
		t.Fatalf("core not running: announced %v", got)
	}
	state.live.Store(true)
	waitUntilTrue(t, "the folder marker", func() bool { return slices.Contains(l.workCoreFeatures(t), ui) })
	if got := l.workCoreFeatures(t); slices.Contains(got, dialog) != (runtime.GOOS == "darwin") {
		t.Fatalf("dialog marker in %v on %s", got, runtime.GOOS)
	}
	if got := orch.AnnouncedCapabilities(l.workCoreFeatures(t)); !slices.Contains(got, ui) || !slices.Contains(got, brief) || orch.ValidCapabilityName(brief) {
		t.Fatalf("the folder and project markers must be announced and cannot be granted: %v", got)
	}
	state.live.Store(false)
	waitUntilTrue(t, "the folder markers taken back", func() bool {
		got := l.workCoreFeatures(t)
		return !slices.Contains(got, ui) && !slices.Contains(got, dialog) && !slices.Contains(got, brief)
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run: %v", err)
	}
}

// TestWorkCoreAnnouncesRoleToolsAndConsentWhileLive checks both markers through the host inventory.
func TestWorkCoreAnnouncesRoleToolsAndConsentWhileLive(t *testing.T) {
	t.Parallel()
	state := &coreState{}
	state.enabled.Store(true)
	l, w := newWorkCoreWorker(t, state.get)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := runWorker(ctx, w)
	waitReady(t, w)
	tools, consent := workbridgev1.CapabilityWorkRoleToolsV1, workbridgev1.CapabilityWorkRoleToolConsentV1
	if got := l.workCoreFeatures(t); slices.Contains(got, tools) || slices.Contains(got, consent) {
		t.Fatalf("core not running: announced %v", got)
	}
	state.live.Store(true)
	waitUntilTrue(t, "the role tools and consent markers", func() bool {
		got := l.workCoreFeatures(t)
		return slices.Contains(got, tools) && slices.Contains(got, consent)
	})
	if got := orch.AnnouncedCapabilities(l.workCoreFeatures(t)); !slices.Contains(got, tools) || !slices.Contains(got, consent) {
		t.Fatalf("the Orchestrator keeps %v, want the role tools and consent markers", got)
	}
	state.live.Store(false)
	waitUntilTrue(t, "the role tools and consent markers taken back", func() bool {
		got := l.workCoreFeatures(t)
		return !slices.Contains(got, tools) && !slices.Contains(got, consent)
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run: %v", err)
	}
}

// TestAHostAnnouncesWorkImageToolsOnlyForAMCPCapableExecutor: the typed-image marker requires both a verified local Work core and
// per-job MCP support on this selected executor, so a text-only or older executor cannot receive an image tool.
func TestAHostAnnouncesWorkImageToolsOnlyForAMCPCapableExecutor(t *testing.T) {
	t.Parallel()
	state := &coreState{}
	state.enabled.Store(true)
	state.live.Store(true)
	state.imageOutput.Store(true)
	image := workbridgev1.CapabilityWorkRoleImageOutputV1
	for _, tc := range []struct {
		name     string
		features []string
		want     bool
	}{
		{name: "executor without per-job MCP"},
		{name: "executor with per-job MCP", features: []string{"mcp:per-job"}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			link, worker := newWorkCoreWorkerWithExecutor(t, state.get, executorWithFeatures{cli: &cli{digest: "d1"}, features: tc.features})
			if err := worker.Register(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := slices.Contains(link.workCoreFeatures(t), image); got != tc.want {
				t.Fatalf("image capability present %v, want %v", got, tc.want)
			}
		})
	}
}
